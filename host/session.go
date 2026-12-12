package host

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/protocol"
)

// Session is one bound harness session plus the host's run bookkeeping.
//
// Turns are serialized: a harness session runs at most one turn at a time
// (architecture §4), so a second Submit is queued instead of racing the first.
// Only one run is active; the queue drains in order when a turn completes.
type Session struct {
	host  *Host
	id    string
	name  string
	bound harness.BoundSession
	ctx   context.Context

	mu     sync.Mutex
	busy   bool
	queue  []protocol.Input
	handle harness.RunHandle
	closed bool
}

// ID is the lipstick session identity (stable, routeable, logged).
func (s *Session) ID() string { return s.id }

// Name is the human label.
func (s *Session) Name() string { return s.name }

// Ref is the driver-encoded resumable reference.
func (s *Session) Ref() harness.SessionRef { return s.bound.Ref() }

// Busy reports whether a turn is running.
func (s *Session) Busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy
}

// Queued reports how many turns are waiting.
func (s *Session) Queued() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queue)
}

// Submit starts a turn, or queues it behind the active one. It never blocks on
// the harness: the run's events arrive through the host bus.
func (s *Session) Submit(in protocol.Input) error {
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		return ErrClosed
	case s.busy:
		if len(s.queue) >= s.host.cfg.MaxQueue {
			s.mu.Unlock()
			return ErrQueueFull
		}
		s.queue = append(s.queue, in)
		s.mu.Unlock()
		return nil
	default:
		s.busy = true
		s.mu.Unlock()
		s.launch(in)
		return nil
	}
}

// launch starts a run. The caller has already marked the session busy.
func (s *Session) launch(in protocol.Input) {
	h, err := s.bound.Run(s.ctx, in)
	if err != nil {
		s.host.fail(s.id, fmt.Errorf("host: run: %w", err))
		s.advance()
		return
	}

	runID := s.host.cfg.NewID()
	s.mu.Lock()
	s.handle = h
	s.mu.Unlock()

	s.host.wg.Add(1)
	go s.pump(h, runID)
}

// pump forwards the run's events into the host bus and, when the turn ends,
// starts the next queued input.
func (s *Session) pump(h harness.RunHandle, runID string) {
	defer s.host.wg.Done()

	for ev := range h.Events() {
		if ev.SessionID == "" {
			ev.SessionID = s.id
		}
		if ev.RunID == "" {
			ev.RunID = runID
		}
		s.host.publish(ev)
	}

	if _, err := h.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		// A closed stream is a dead harness, not a protocol event; report it
		// so the UI can say why the turn stopped.
		s.host.fail(s.id, fmt.Errorf("host: run ended: %w", err))
	}
	s.advance()
}

// advance clears the active run and starts the next queued input, or goes
// idle. The queue is drained synchronously; its depth is bounded by MaxQueue.
func (s *Session) advance() {
	s.mu.Lock()
	s.handle = nil
	if s.closed || len(s.queue) == 0 {
		s.busy = false
		s.queue = nil
		s.mu.Unlock()
		return
	}
	next := s.queue[0]
	s.queue = s.queue[1:]
	s.mu.Unlock()
	s.launch(next)
}

// Interrupt stops the active turn and drops queued ones. Real drivers expose
// Interruptible; otherwise the run handle's cooperative cancel is the only
// lever, and the supervisor (later) owns hard kills.
func (s *Session) Interrupt(ctx context.Context) error {
	s.mu.Lock()
	s.queue = nil
	handle := s.handle
	s.mu.Unlock()

	if i, ok := s.bound.(harness.Interruptible); ok {
		return i.Interrupt(ctx)
	}
	if handle != nil {
		return handle.Cancel(ctx)
	}
	return nil
}

func (s *Session) close(ctx context.Context) error {
	s.mu.Lock()
	already := s.closed
	s.closed = true
	s.queue = nil
	s.mu.Unlock()
	if already {
		return nil
	}
	return s.bound.Close(ctx)
}
