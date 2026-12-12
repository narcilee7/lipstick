package host

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/lipstick-dev/lipstick/assembly"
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
	// history is the bounded durable prefix of the session, kept in memory
	// for context assembly. The event log remains the source of truth; this
	// is a read cache so assembling a turn does not need a storage call.
	history []protocol.Event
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
	// Assemble before the run starts: the harness must receive the world
	// state as part of its prompt, not as a side channel it might ignore.
	var assembled *assembly.Result
	if s.host.cfg.Assembler != nil {
		res, err := s.host.cfg.Assembler.Assemble(s.ctx, assembly.Turn{
			SessionID: s.id,
			Agent:     s.host.cfg.AgentInstanceID,
			Prompt:    harness.PromptText(protocol.Input{Messages: in.Messages}),
			History:   s.historySnapshot(),
			Now:       s.host.cfg.Now(),
		})
		if err != nil {
			s.host.cfg.OnError(fmt.Errorf("host: assemble context: %w", err))
		} else {
			if !res.Empty() {
				in.Context = res.Text
			}
			assembled = &res
		}
	}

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
	go s.pump(h, runID, harness.PromptText(protocol.Input{Messages: in.Messages}), assembled)
}

// historySnapshot returns a copy of the durable history for providers.
func (s *Session) historySnapshot() []protocol.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]protocol.Event, len(s.history))
	copy(out, s.history)
	return out
}

// recordHistory keeps the bounded durable prefix used for assembly.
func (s *Session) recordHistory(ev protocol.Event) {
	if !ev.Type.Durable() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history = append(s.history, ev)
	if limit := s.host.cfg.HistoryLimit; limit > 0 && len(s.history) > limit {
		s.history = append([]protocol.Event(nil), s.history[len(s.history)-limit:]...)
	}
}

func contextPayload(res assembly.Result) *protocol.ContextPayload {
	p := &protocol.ContextPayload{
		Bytes:     res.Bytes,
		Sources:   res.Sources(),
		Truncated: res.Truncated,
	}
	for _, f := range res.Dropped {
		p.Dropped = append(p.Dropped, f.Source)
	}
	for _, e := range res.Errors {
		p.Errors = append(p.Errors, e.Error())
	}
	return p
}

// pump forwards the run's events into the host bus and, when the turn ends,
// starts the next queued input.
func (s *Session) pump(h harness.RunHandle, runID, prompt string, assembled *assembly.Result) {
	defer s.host.wg.Done()

	var said strings.Builder
	var answer string
	announced := false
	for ev := range h.Events() {
		if ev.SessionID == "" {
			ev.SessionID = s.id
		}
		if ev.RunID == "" {
			ev.RunID = runID
		}
		// Streaming deltas are ephemeral: they reach live subscribers and are
		// then dropped. The turn's answer is assembled here and published as
		// one durable message, which is what makes a session replayable at
		// all ("what did it say", not just "a turn happened").
		if ev.Type == protocol.EventTextDelta {
			if p, ok := ev.Payload.(protocol.TextDeltaPayload); ok {
				said.WriteString(p.Delta)
			}
		}
		if ev.Type == protocol.EventTurnCompleted && said.Len() > 0 {
			answer = said.String()
			s.host.publish(protocol.Event{
				SessionID: s.id,
				RunID:     runID,
				Type:      protocol.EventAgentMessage,
				// Pointer payload: events read back from storage are
				// decoded into pointers, so live and replayed events must
				// have the same dynamic type or subscribers miss one of them.
				Payload: &protocol.AgentMessagePayload{Text: answer},
			})
			said.Reset()
		}
		s.host.publish(ev)
		s.recordHistory(ev)
		// The contract says a run opens with system_init. The context
		// accounting follows it, before any other content, so a replay
		// shows what the agent knew as it started.
		if !announced {
			announced = true
			if assembled != nil {
				s.host.publish(protocol.Event{
					SessionID: s.id,
					RunID:     runID,
					Type:      protocol.EventContext,
					Payload:   contextPayload(*assembled),
				})
			}
		}
	}

	if _, err := h.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		// A closed stream is a dead harness, not a protocol event; report it
		// so the UI can say why the turn stopped.
		s.host.fail(s.id, fmt.Errorf("host: run ended: %w", err))
	}
	if answer != "" && s.host.cfg.Recorder != nil {
		if err := s.host.cfg.Recorder.RecordTurn(s.ctx, s.id, prompt, answer); err != nil {
			s.host.cfg.OnError(fmt.Errorf("host: record turn: %w", err))
		}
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
