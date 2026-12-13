// Package host is the runtime that sits between a harness driver and every
// presentation surface. It owns the provider lifecycle, the session's bound
// process, the run queue, approval decisions and the event fan-out; it renders
// nothing and knows nothing about channels or terminals.
//
// The split matters: `apps/cli` decides *what to run* (flags, provider,
// storage) and *how to show it* (TUI or one-shot), while this package decides
// *how a session is kept alive*. The TUI's Controller interface is satisfied
// structurally by Host, so the presentation layer never imports host internals
// and host never imports the presentation layer.
//
// Events are persisted before they are published: a durable event that
// reached a subscriber but not the log would be lost on restart. Ephemeral
// events (text deltas, progress) are publish-only by contract.
package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/lipstick-dev/lipstick/assembly"
	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/eventbus"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/redact"
	"github.com/lipstick-dev/lipstick/storage"
)

// Errors the host reports.
var (
	// ErrNotStarted: Start was not called (or failed).
	ErrNotStarted = errors.New("host: not started")
	// ErrUnknownSession: no session with that id was opened.
	ErrUnknownSession = errors.New("host: unknown session")
	// ErrQueueFull: the session already has the maximum number of queued turns.
	ErrQueueFull = errors.New("host: input queue full")
	// ErrClosed: the host is shutting down.
	ErrClosed = errors.New("host: closed")
)

// Config assembles a Host. Provider is required; Store and EventLog are
// optional (nil disables persistence, which is what tests want).
type Config struct {
	Provider harness.Provider
	// Store persists session metadata; nil disables it.
	Store storage.Store
	// EventLog persists durable events; nil disables it.
	EventLog storage.EventLog
	// AgentInstanceID scopes session records. Defaults to "main".
	AgentInstanceID string
	// WorkDir is the harness working directory. Defaults to the process cwd.
	WorkDir string
	// Env is passed to the harness runtime.
	Env map[string]string
	// Args are definition-level engine arguments from the resource binder
	// (--bare, --append-system-prompt, ...). Session-specific arguments live in
	// SessionSpec for engines that spawn per session.
	Args []string
	// Model is the definition's preferred model, applied at runtime start for
	// engines that take it there.
	Model string
	// Wrap prepares the harness process for sandboxed execution. It is applied
	// once, when the runtime starts; per-session enforcement is a driver-level
	// (harness-internal) concern for engines that share one process.
	Wrap harness.ProcessWrapper
	// Redactor, when set, removes known secret values from every event before
	// it is persisted and before it fans out. One policy, one place: a durable
	// event and a live subscriber must not disagree about what was said.
	Redactor *redact.Redactor
	// Approvals, when set, is the broker shared by the driver's approval
	// handler and Session.Resolve. Compose sets it so the policy engine and
	// the surfaces answer through one instance; nil creates a private broker.
	Approvals *Broker
	// MaxQueue is the per-session backlog for turns submitted while a run is
	// active. Defaults to 8.
	MaxQueue int
	// Assembler builds the world-state for each turn from the prompt and the
	// session's recent durable history. Nil disables assembly.
	Assembler *assembly.Assembler
	// HistoryLimit bounds the durable events kept for assembly. Defaults to
	// 200; an unbounded history would make every turn more expensive than
	// the last.
	HistoryLimit int
	// Recorder, when set, receives every completed turn. It is how memory
	// grows from conversation rather than only from files the agent edited.
	// A recorder failure is reported through OnError and never fails a run.
	Recorder TurnRecorder

	// NewID generates session and run ids. Defaults to a random id.
	NewID func() string
	// Now is injectable time. Defaults to time.Now.
	Now func() time.Time
	// OnError observes background failures that cannot be returned to a
	// caller (pump errors, a failed event-log append). Defaults to a no-op.
	OnError func(error)
	// SessionTokenLimit and DailyTokenLimit stop a run once cumulative
	// input plus output tokens pass the ceiling. Zero leaves that ceiling
	// off. AddDaily folds one charge into the UTC day's total and returns
	// the new total; a daily ceiling with a nil adder is itself a stop.
	SessionTokenLimit int
	DailyTokenLimit   int
	AddDaily          func(tokens int) (int, error)
}

// TurnRecorder observes completed turns. Implementations live outside host
// (memory.Recorder satisfies this structurally), so the host never imports a
// storage layer it does not own.
type TurnRecorder interface {
	RecordTurn(ctx context.Context, sessionID, user, assistant string) error
}

// Host owns one harness runtime and the sessions created from it.
type Host struct {
	cfg Config

	mu       sync.Mutex
	rt       harness.Runtime
	caps     harness.CapabilitySet
	sessions map[string]*Session
	started  bool
	closed   bool

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	bus       *eventbus.Bus
	approvals *Broker
}

// New validates the configuration. Call Start before opening sessions.
func New(cfg Config) (*Host, error) {
	if cfg.Provider == nil {
		return nil, errors.New("host: provider is required")
	}
	if cfg.MaxQueue <= 0 {
		cfg.MaxQueue = 8
	}
	if cfg.HistoryLimit <= 0 {
		cfg.HistoryLimit = 200
	}
	if cfg.AgentInstanceID == "" {
		cfg.AgentInstanceID = "main"
	}
	if cfg.NewID == nil {
		cfg.NewID = newID
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.OnError == nil {
		cfg.OnError = func(error) {}
	}
	broker := cfg.Approvals
	if broker == nil {
		broker = NewBroker()
	}
	h := &Host{
		cfg:       cfg,
		sessions:  make(map[string]*Session),
		bus:       eventbus.New(),
		approvals: broker,
	}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	return h, nil
}

// Start launches the harness runtime and probes its effective capabilities.
// Declared capabilities are not trusted: what the process reports after start
// is what the host and the UI show.
func (h *Host) Start(ctx context.Context) error {
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		return nil
	}
	if h.closed {
		h.mu.Unlock()
		return ErrClosed
	}
	provider := h.cfg.Provider
	h.mu.Unlock()

	rt, err := provider.Start(ctx, harness.RuntimeSpec{
		WorkDir: h.cfg.WorkDir,
		Env:     h.cfg.Env,
		Args:    h.cfg.Args,
		Model:   h.cfg.Model,
		Wrap:    h.cfg.Wrap,
	})
	if err != nil {
		return fmt.Errorf("host: start harness: %w", err)
	}

	h.mu.Lock()
	h.rt = rt
	h.caps = rt.Capabilities()
	h.started = true
	h.mu.Unlock()
	return nil
}

// Capabilities reports the probed capability set.
func (h *Host) Capabilities() harness.CapabilitySet {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.caps
}

// Approvals is the broker drivers consult for intercepted approvals.
func (h *Host) Approvals() *Broker { return h.approvals }

// ProviderName is the driver name from Provider.Info.
func (h *Host) ProviderName() string { return h.cfg.Provider.Info().Name }

// Events subscribes to the session event stream. Every subscriber gets every
// event; durable events are persisted before publication.
func (h *Host) Events() <-chan protocol.Event { return h.bus.Subscribe() }

// Subscribe is the explicit form of Events, for callers that will unsubscribe.
func (h *Host) Subscribe() chan protocol.Event { return h.bus.Subscribe() }

// Unsubscribe releases a subscription.
func (h *Host) Unsubscribe(ch chan protocol.Event) { h.bus.Unsubscribe(ch) }

// OpenSession creates a harness session and records its metadata. The id is
// caller-supplied so a route, a terminal and the event log can agree on it.
func (h *Host) OpenSession(ctx context.Context, opts SessionOptions) (*Session, error) {
	h.mu.Lock()
	rt, started, closed := h.rt, h.started, h.closed
	h.mu.Unlock()
	if closed {
		return nil, ErrClosed
	}
	if !started {
		return nil, ErrNotStarted
	}

	if opts.ID == "" {
		opts.ID = h.cfg.NewID()
	}
	if opts.Name == "" {
		opts.Name = opts.ID
	}

	h.mu.Lock()
	if _, exists := h.sessions[opts.ID]; exists {
		h.mu.Unlock()
		return nil, fmt.Errorf("host: session %q already open", opts.ID)
	}
	h.mu.Unlock()

	spec := opts.Spec
	spec.ID, spec.Name = opts.ID, opts.Name
	if spec.Model == "" {
		spec.Model = opts.Model
	}

	// A stored driver handle means this id existed before (daemon restart,
	// resumed CLI session). Reopening the engine session is what makes
	// "same session after a restart" true rather than a fresh conversation
	// under an old identity.
	var existing storage.SessionRecord
	ref := harness.SessionRef{}
	if h.cfg.Store != nil {
		rec, gerr := h.cfg.Store.Sessions().Get(ctx, opts.ID)
		switch {
		case gerr == nil:
			existing = rec
			ref = harness.SessionRef{Driver: rec.RefDriver, Value: rec.RefValue}
		case !errors.Is(gerr, storage.ErrNotFound):
			h.cfg.OnError(fmt.Errorf("host: read session record: %w", gerr))
		}
	}

	var (
		bound harness.BoundSession
		err   error
	)
	if ref.Value != "" {
		if resumable, ok := rt.(harness.Resumable); ok {
			bound, err = resumable.Resume(ctx, ref)
			if err != nil {
				// The engine may have garbage-collected the session or the
				// handle may be from another driver. A fresh session is the
				// honest fallback; the failure is reported, not hidden.
				h.cfg.OnError(fmt.Errorf("host: resume session %s: %w (starting fresh)", opts.ID, err))
				bound = nil
			}
		}
	}
	if bound == nil {
		bound, err = rt.NewSession(ctx, spec)
		if err != nil {
			return nil, fmt.Errorf("host: open session: %w", err)
		}
	}
	// Apply the translated policy through the capability interface, so it also
	// lands on a session that was resumed rather than created.
	if len(spec.Sandbox) > 0 {
		if sc, ok := bound.(harness.SandboxConfigurable); ok {
			if serr := sc.SetSandbox(spec.Sandbox); serr != nil {
				h.cfg.OnError(fmt.Errorf("host: apply sandbox policy: %w", serr))
			}
		} else {
			h.cfg.OnError(fmt.Errorf("host: harness %q does not accept a sandbox policy (capability disagrees with the contract)", h.ProviderName()))
		}
	}

	s := &Session{
		host:  h,
		id:    opts.ID,
		name:  opts.Name,
		bound: bound,
		ctx:   h.ctx,
	}
	h.mu.Lock()
	h.sessions[opts.ID] = s
	h.mu.Unlock()

	if h.cfg.Store != nil {
		now := h.cfg.Now()
		created := now
		if !existing.CreatedAt.IsZero() {
			created = existing.CreatedAt // birth time is immutable
		}
		boundRef := bound.Ref()
		rec := storage.SessionRecord{
			ID:              opts.ID,
			AgentInstanceID: h.cfg.AgentInstanceID,
			Name:            opts.Name,
			Provider:        opts.Provider,
			Model:           opts.Model,
			RefDriver:       boundRef.Driver,
			RefValue:        boundRef.Value,
			CreatedAt:       created,
			UpdatedAt:       now,
		}
		if err := h.cfg.Store.Sessions().Upsert(ctx, rec); err != nil {
			// The harness session exists; failing to record it is not a
			// reason to strand the caller, but it must be visible.
			h.cfg.OnError(fmt.Errorf("host: record session: %w", err))
		}
	}
	return s, nil
}

// SessionOptions describes a session to open.
type SessionOptions struct {
	ID   string
	Name string
	// Provider and Model are the recorded model preference (metadata only;
	// lipstick never proxies model traffic).
	Provider string
	Model    string

	// Spec carries the world the session runs in (workspace, env, engine
	// args, system prompt, resource digest), produced by the resource
	// binder. ID and Name in Spec are ignored in favor of the fields above.
	Spec harness.SessionSpec
	// DefinitionDigest records which definition produced this session.
	DefinitionDigest string
}

// Session returns an open session.
func (h *Host) Session(id string) (*Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[id]
	return s, ok
}

// Submit sends one turn to a session. If a run is active the input is queued
// and starts when the current turn completes; the call itself never blocks on
// the harness.
//
// It satisfies the TUI's Controller port.
func (h *Host) Submit(_ context.Context, sessionID string, in protocol.Input) error {
	s, ok := h.Session(sessionID)
	if !ok {
		return ErrUnknownSession
	}
	return s.Submit(in)
}

// Interrupt asks the active run to stop and drops queued turns.
//
// It satisfies the TUI's Controller port.
func (h *Host) Interrupt(ctx context.Context, sessionID string) error {
	s, ok := h.Session(sessionID)
	if !ok {
		return ErrUnknownSession
	}
	return s.Interrupt(ctx)
}

// Resolve answers a pending approval.
//
// It satisfies the TUI's Controller port.
func (h *Host) Resolve(ctx context.Context, sessionID, approvalID string, decision protocol.ApprovalDecision, reason string) error {
	if _, ok := h.Session(sessionID); !ok {
		return ErrUnknownSession
	}
	return h.approvals.Resolve(ctx, sessionID, approvalID, decision, reason)
}

// Close stops the runtime and every session. Background pumps are given until
// ctx is canceled to drain.
func (h *Host) Close(ctx context.Context) error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	rt := h.rt
	sessions := make([]*Session, 0, len(h.sessions))
	for _, s := range h.sessions {
		sessions = append(sessions, s)
	}
	h.mu.Unlock()

	for _, s := range sessions {
		if err := s.close(ctx); err != nil {
			h.cfg.OnError(fmt.Errorf("host: close session %s: %w", s.id, err))
		}
	}
	if rt != nil {
		if err := rt.Close(ctx); err != nil {
			h.cfg.OnError(fmt.Errorf("host: close runtime: %w", err))
		}
	}
	h.cancel()
	h.bus.CloseAll()

	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Record persists and fans out one event produced outside a harness turn.
// Connector binding and connector-tool decisions use it so the same bus the
// terminal, TUI and IM already read also carries those consequences.
func (h *Host) Record(ev protocol.Event) {
	if h == nil {
		return
	}
	h.publish(ev)
}

// publish persists (durable only) then fans out. Persistence failure is
// reported but never suppresses the event: losing a subscriber's view is worse
// than a gap in the log, and the log itself tells the story.
func (h *Host) publish(ev protocol.Event) {
	if h.cfg.Redactor != nil {
		// Before the append and before the fan-out: the log and the terminal
		// must show the same text, and it must be the redacted one.
		ev = h.cfg.Redactor.Event(ev)
	}
	if ev.Type.Durable() && h.cfg.EventLog != nil && ev.SessionID != "" {
		seq, err := h.cfg.EventLog.Append(context.Background(), ev.SessionID, ev)
		if err != nil {
			h.cfg.OnError(fmt.Errorf("host: append event: %w", err))
		} else if seq > 0 {
			ev.Seq = &seq
		}
	}
	h.bus.Publish(ev)
}

// fail reports a background failure both to the observer and to the session's
// event stream, so a UI shows a reason instead of silence.
func (h *Host) fail(sessionID string, err error) {
	if err == nil {
		return
	}
	h.cfg.OnError(err)
	h.publish(protocol.Event{
		Type:      protocol.EventError,
		SessionID: sessionID,
		Payload:   protocol.ErrorPayload{Message: err.Error()},
	})
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("s-%d", time.Now().UnixNano())
	}
	return "s-" + hex.EncodeToString(b[:])
}
