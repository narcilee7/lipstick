package serve

// Session management for the daemon: the gateway's router owns session
// identity (one session per conversation place), so the manager starts a
// pipeline session with exactly that id and keeps a live handle for inbound
// turns and approval decisions.

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/lipstick-dev/lipstick/compose"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage/sqlite"
)

// ErrUnknownSession is returned when a decision arrives for a conversation that
// never started (or was already closed).
var ErrUnknownSession = errors.New("serve: unknown session")

type entry struct {
	ready chan struct{}
	sess  *compose.Session
	err   error
}

type manager struct {
	ctx  context.Context
	base compose.Options
	db   *sqlite.DB

	// dispatch forwards a session's events to the gateway. Set once, before
	// any session starts.
	dispatch func(ctx context.Context, sessionID string, ev protocol.Event) error

	mu      sync.Mutex
	entries map[string]*entry
	hub     *hub
}

// hub fans a session's live events out to HTTP subscribers. Unlike the durable
// log it may drop: replay is the audit truth, the stream is a view.
type hub struct {
	mu   sync.Mutex
	subs map[string]map[chan protocol.Event]struct{}
}

func newHub() *hub { return &hub{subs: make(map[string]map[chan protocol.Event]struct{})} }

func (h *hub) subscribe(sessionID string) (<-chan protocol.Event, func()) {
	ch := make(chan protocol.Event, 64)
	h.mu.Lock()
	set, ok := h.subs[sessionID]
	if !ok {
		set = make(map[chan protocol.Event]struct{})
		h.subs[sessionID] = set
	}
	set[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if set, ok := h.subs[sessionID]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(h.subs, sessionID)
			}
			close(ch)
		}
		h.mu.Unlock()
	}
}

func (h *hub) publish(sessionID string, ev protocol.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[sessionID] {
		select {
		case ch <- ev:
		default:
			// A stalled reader loses live frames, never the durable log.
		}
	}
}

// Phase reports working while a turn is running or still starting, and idle
// when the conversation is open but waiting.
func (m *manager) Phase(sessionID string) string {
	if m == nil {
		return "idle"
	}
	m.mu.Lock()
	e, ok := m.entries[sessionID]
	m.mu.Unlock()
	if !ok {
		return "idle"
	}
	select {
	case <-e.ready:
	default:
		return "working"
	}
	if e.err != nil || e.sess == nil {
		return "idle"
	}
	if e.sess.Busy() || e.sess.Queued() > 0 {
		return "working"
	}
	return "idle"
}

// Subscribe implements httpapi's live source.
func (m *manager) Subscribe(sessionID string) (<-chan protocol.Event, func(), error) {
	ch, release := m.hub.subscribe(sessionID)
	return ch, release, nil
}

func newManager(ctx context.Context, base compose.Options, db *sqlite.DB) *manager {
	return &manager{
		ctx:     ctx,
		base:    base,
		db:      db,
		entries: make(map[string]*entry),
		hub:     newHub(),
	}
}

// Accept implements gateway.Sink: hand a turn to the session bound to this
// conversation, starting it on first contact.
func (m *manager) Accept(ctx context.Context, sessionID string, in protocol.Input) error {
	sess, err := m.session(ctx, sessionID)
	if err != nil {
		return err
	}
	return sess.Submit(ctx, in)
}

// Resolve implements gateway.Approver: forward a human decision to the live
// session. A decision for a session that is gone is reported, not swallowed.
func (m *manager) Resolve(ctx context.Context, sessionID, approvalID string, decision protocol.ApprovalDecision, reason string) error {
	m.mu.Lock()
	e, ok := m.entries[sessionID]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownSession, sessionID)
	}
	select {
	case <-e.ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	if e.err != nil || e.sess == nil {
		return fmt.Errorf("%w: %s", ErrUnknownSession, sessionID)
	}
	return e.sess.Resolve(ctx, approvalID, decision, reason)
}

// session returns the live session for a conversation, starting exactly one
// even when several inbound messages race on first contact.
func (m *manager) session(ctx context.Context, sessionID string) (*compose.Session, error) {
	m.mu.Lock()
	if e, ok := m.entries[sessionID]; ok {
		m.mu.Unlock()
		select {
		case <-e.ready:
			return e.sess, e.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	e := &entry{ready: make(chan struct{})}
	m.entries[sessionID] = e
	m.mu.Unlock()

	opts := m.base
	opts.SessionID = sessionID
	opts.Prompt = "" // the surface submits each turn
	prep, err := compose.Prepare(opts)
	if err == nil {
		e.sess, err = compose.Start(m.ctx, prep, opts)
	}
	e.err = err
	close(e.ready)

	if err != nil {
		m.mu.Lock()
		delete(m.entries, sessionID)
		m.mu.Unlock()
		return nil, err
	}

	// Forward the session's events to the gateway (answers, approvals,
	// errors). Reading stops when the daemon shuts down.
	go m.forward(sessionID, e.sess)
	return e.sess, nil
}

func (m *manager) forward(sessionID string, sess *compose.Session) {
	for {
		select {
		case <-m.ctx.Done():
			return
		case ev, ok := <-sess.Events:
			if !ok {
				return
			}
			m.hub.publish(sessionID, ev)
			if m.dispatch != nil {
				_ = m.dispatch(m.ctx, sessionID, ev)
			}
		}
	}
}

// Close closes every live session, which captures memory and releases its
// sandbox, tool socket and harness process.
func (m *manager) Close(ctx context.Context) {
	m.mu.Lock()
	sessions := make([]*compose.Session, 0, len(m.entries))
	for _, e := range m.entries {
		<-e.ready
		if e.sess != nil {
			sessions = append(sessions, e.sess)
		}
	}
	m.mu.Unlock()

	for _, sess := range sessions {
		_ = sess.Close(ctx)
	}
}
