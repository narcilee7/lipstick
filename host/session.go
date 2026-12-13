package host

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/lipstick-dev/lipstick/assembly"
	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/runwatch"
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

	mu    sync.Mutex
	busy  bool
	queue []queuedTurn
	// lastInputTokens is the prompt size the engine reported most recently
	// (usage event). spent is the cumulative input plus output of this
	// session, the number the session ceiling compares against.
	lastInputTokens int
	spent           int
	budgetHit       bool
	handle          harness.RunHandle
	closed          bool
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

// queuedTurn is a waiting input plus the turn id it will be stamped with.
// Generating the id at Submit time (not at launch) means a turn keeps its
// identity while it waits behind a running one.
type queuedTurn struct {
	id string
	in protocol.Input
}

// Submit starts a turn, or queues it behind the active one. It never blocks on
// the harness: the run's events arrive through the host bus.
func (s *Session) Submit(in protocol.Input) error {
	turnID := s.host.cfg.NewID()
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
		s.queue = append(s.queue, queuedTurn{id: turnID, in: in})
		s.mu.Unlock()
		return nil
	default:
		s.busy = true
		s.mu.Unlock()
		s.launch(in, turnID)
		return nil
	}
}

// launch starts a run. The caller has already marked the session busy.
func (s *Session) launch(in protocol.Input, turnID string) {
	// Assemble before the run starts: the harness must receive the world
	// state as part of its prompt, not as a side channel it might ignore.
	var assembled *assembly.Result
	if s.host.cfg.Assembler != nil {
		res, err := s.host.cfg.Assembler.Assemble(s.ctx, assembly.Turn{
			SessionID:   s.id,
			TurnID:      turnID,
			Agent:       s.host.cfg.AgentInstanceID,
			Prompt:      harness.PromptText(protocol.Input{Messages: in.Messages}),
			History:     s.historySnapshot(),
			InputTokens: s.inputTokens(),
			Now:         s.host.cfg.Now(),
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
	go s.pump(h, runID, turnID, harness.PromptText(protocol.Input{Messages: in.Messages}), assembled)
}

// historySnapshot returns a copy of the durable history for providers.
// inputTokens reports the last engine-reported prompt size.
func (s *Session) inputTokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastInputTokens
}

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

func contextPayload(res assembly.Result, inputTokens int) *protocol.ContextPayload {
	p := &protocol.ContextPayload{
		Bytes:       res.Bytes,
		BudgetBytes: res.Budget,
		InputTokens: inputTokens,
		Sources:     res.Sources(),
		Truncated:   res.Truncated,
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
func (s *Session) pump(h harness.RunHandle, runID, turnID, prompt string, assembled *assembly.Result) {
	defer s.host.wg.Done()

	var (
		said      strings.Builder
		answer    string
		announced bool
		step      int
	)

	// stamp gives every event its turn identity. Durable events advance the
	// step; ephemeral ones ride the current one, so a delta can be placed
	// between the structural events around it.
	stamp := func(ev *protocol.Event) {
		ev.TurnID = turnID
		if ev.Type.Durable() {
			step++
		}
		ev.Step = step
	}

	for ev := range h.Events() {
		if ev.SessionID == "" {
			ev.SessionID = s.id
		}
		if ev.RunID == "" {
			ev.RunID = runID
		}
		if ev.Type == protocol.EventUsage {
			if p, ok := protocol.PayloadAs[protocol.UsagePayload](ev); ok {
				if p.InputTokens > 0 {
					s.mu.Lock()
					s.lastInputTokens = p.InputTokens
					s.mu.Unlock()
				}
				if reason, over := s.charge(p.InputTokens + p.OutputTokens); over {
					s.host.publish(protocol.Event{
						SessionID: s.id,
						Type:      protocol.EventError,
						TurnID:    turnID,
						Payload:   protocol.ErrorPayload{Message: reason},
					})
					_ = s.Interrupt(s.ctx)
				}
			}
		}
		if ev.Type == protocol.EventApprovalResolved && ev.CausedBy == "" {
			// The resolution is caused by the request it answers; using the
			// approval id keeps the pair navigable in an audit projection.
			if p, ok := protocol.PayloadAs[protocol.ApprovalResolvedPayload](ev); ok {
				ev.CausedBy = p.ApprovalID
			}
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
			msg := protocol.Event{
				SessionID: s.id,
				RunID:     runID,
				Type:      protocol.EventAgentMessage,
				// Pointer payload: events read back from storage are
				// decoded into pointers, so live and replayed events must
				// have the same dynamic type or subscribers miss one of them.
				Payload: &protocol.AgentMessagePayload{Text: answer},
			}
			stamp(&msg)
			s.host.publish(msg)
			s.recordHistory(msg)
			said.Reset()
		}
		stamp(&ev)
		s.host.publish(ev)
		s.recordHistory(ev)
		// The contract says a run opens with system_init. The context
		// accounting follows it, before any other content, so a replay
		// shows what the agent knew as it started.
		if !announced {
			announced = true
			if assembled != nil {
				ctxEv := protocol.Event{
					SessionID: s.id,
					RunID:     runID,
					Type:      protocol.EventContext,
					Payload:   contextPayload(*assembled, s.inputTokens()),
				}
				stamp(&ctxEv)
				s.host.publish(ctxEv)
				s.recordHistory(ctxEv)
			}
		}
	}

	if _, err := h.Wait(); err != nil && !errors.Is(err, context.Canceled) && !s.endedByBudget(err) {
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
	s.launch(next.in, next.id)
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

// charge adds one usage report to the session and, when a ceiling is set,
// to the daily ledger. The second return is true only the first time a
// ceiling is crossed, so a noisy engine does not interrupt on every later
// token.
func (s *Session) charge(tokens int) (string, bool) {
	if tokens <= 0 || s.host == nil {
		return "", false
	}
	limitS := s.host.cfg.SessionTokenLimit
	limitD := s.host.cfg.DailyTokenLimit
	if limitS <= 0 && limitD <= 0 {
		return "", false
	}
	s.mu.Lock()
	if s.budgetHit {
		s.mu.Unlock()
		return "", false
	}
	s.spent += tokens
	spent := s.spent
	s.mu.Unlock()

	if limitD > 0 && s.host.cfg.AddDaily == nil {
		s.markBudget()
		return "budget: daily token limit is set but no ledger is wired", true
	}
	var daily int
	if limitD > 0 {
		total, err := s.host.cfg.AddDaily(tokens)
		if err != nil {
			s.markBudget()
			if s.host.cfg.OnError != nil {
				s.host.cfg.OnError(fmt.Errorf("host: daily budget: %w", err))
			}
			return "budget: daily total could not be recorded", true
		}
		daily = total
	}
	if limitS > 0 && spent > limitS {
		s.markBudget()
		return fmt.Sprintf("budget: session token limit reached (%d > %d)", spent, limitS), true
	}
	if limitD > 0 && daily > limitD {
		s.markBudget()
		return fmt.Sprintf("budget: daily token limit reached (%d > %d)", daily, limitD), true
	}
	return "", false
}

// endedByBudget reports a stream end that this host caused, by stopping the run
// at a token ceiling.
//
// The ceiling's own error event is already durable and specific ("session token
// limit reached (21989 > 200)"). Letting the engine's stream end also surface as
// "run ended: event stream ended" adds a second, vaguer error that reads like a
// harness failure and buries the real reason.
func (s *Session) endedByBudget(err error) bool {
	if !errors.Is(err, runwatch.ErrStreamEnded) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.budgetHit
}

func (s *Session) markBudget() {
	s.mu.Lock()
	s.budgetHit = true
	s.mu.Unlock()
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
