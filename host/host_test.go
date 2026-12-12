package host

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage/mem"
)

func textInput(s string) protocol.Input {
	return protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: s}},
	}}}
}

func drainUntil(t *testing.T, ch <-chan protocol.Event, done func(protocol.Event) bool) []protocol.Event {
	t.Helper()
	var out []protocol.Event
	timeout := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, ev)
			if done(ev) {
				return out
			}
		case <-timeout:
			t.Fatalf("timed out after %d events", len(out))
		}
	}
}

// --- scripted provider: runs block until the test releases them ----------

type scriptProvider struct {
	mu         sync.Mutex
	started    chan string
	release    chan struct{}
	interrupts int
}

func newScriptProvider() *scriptProvider {
	return &scriptProvider{
		started: make(chan string, 16),
		release: make(chan struct{}, 16),
	}
}

func (p *scriptProvider) Info() harness.ProviderInfo { return harness.ProviderInfo{Name: "script"} }

func (p *scriptProvider) Start(context.Context, harness.RuntimeSpec) (harness.Runtime, error) {
	return &scriptRuntime{p: p}, nil
}

type scriptRuntime struct{ p *scriptProvider }

func (r *scriptRuntime) Capabilities() harness.CapabilitySet {
	return harness.CapabilitySet{Streaming: true, Approval: "intercept"}
}

func (r *scriptRuntime) NewSession(context.Context, harness.SessionSpec) (harness.BoundSession, error) {
	return &scriptSession{p: r.p}, nil
}

func (r *scriptRuntime) Close(context.Context) error { return nil }

type scriptSession struct{ p *scriptProvider }

func (s *scriptSession) Ref() harness.SessionRef {
	return harness.SessionRef{Driver: "script", Value: "ref"}
}

func (s *scriptSession) Run(_ context.Context, in protocol.Input) (harness.RunHandle, error) {
	text := ""
	for _, m := range in.Messages {
		for _, b := range m.Content {
			text += b.Text
		}
	}
	events := make(chan protocol.Event, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(events)
		s.p.started <- text
		<-s.p.release
		events <- protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: text}}
		events <- protocol.Event{Type: protocol.EventTurnCompleted, Payload: protocol.TurnCompletedPayload{StopReason: "stop"}}
	}()
	return &scriptHandle{events: events, done: done}, nil
}

func (s *scriptSession) Close(context.Context) error { return nil }

func (s *scriptSession) Interrupt(context.Context) error {
	s.p.mu.Lock()
	s.p.interrupts++
	s.p.mu.Unlock()
	return nil
}

type scriptHandle struct {
	events chan protocol.Event
	done   chan struct{}
}

func (h *scriptHandle) Events() <-chan protocol.Event { return h.events }
func (h *scriptHandle) Wait() (harness.RunResult, error) {
	<-h.done
	return harness.RunResult{StopReason: "stop"}, nil
}
func (h *scriptHandle) Cancel(context.Context) error { return nil }

// --- tests ---------------------------------------------------------------

func newTestHost(t *testing.T, cfg Config) *Host {
	t.Helper()
	if cfg.Provider == nil {
		cfg.Provider = newScriptProvider()
	}
	h, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = h.Close(ctx)
	})
	return h
}

func TestSubmitStreamsEventsAndPersists(t *testing.T) {
	log := mem.NewEventLog()
	p := newScriptProvider()
	h := newTestHost(t, Config{Provider: p, EventLog: log})
	if _, err := h.OpenSession(context.Background(), SessionOptions{ID: "s1", Name: "test"}); err != nil {
		t.Fatal(err)
	}

	ch := h.Subscribe()
	defer h.Unsubscribe(ch)

	if err := h.Submit(context.Background(), "s1", textInput("hi")); err != nil {
		t.Fatal(err)
	}
	p.release <- struct{}{}

	events := drainUntil(t, ch, func(ev protocol.Event) bool {
		return ev.Type == protocol.EventTurnCompleted
	})

	var sawText bool
	for _, ev := range events {
		if ev.SessionID != "s1" {
			t.Fatalf("event without session id: %+v", ev)
		}
		if ev.Type == protocol.EventTextDelta {
			sawText = true
		}
		if ev.Type == protocol.EventTurnCompleted && ev.Seq == nil {
			t.Fatal("durable turn_completed was not persisted")
		}
	}
	if !sawText {
		t.Fatal("no text delta reached the subscriber")
	}

	// Durable events landed in the log; ephemeral deltas did not. The turn's
	// answer is assembled into one durable agent_message, so a replayed
	// session shows what was said instead of only that a turn happened.
	stored, err := log.Read(context.Background(), "s1", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 {
		t.Fatalf("stored = %+v", stored)
	}
	if stored[0].Type != protocol.EventAgentMessage || stored[1].Type != protocol.EventTurnCompleted {
		t.Fatalf("stored types = %v, %v", stored[0].Type, stored[1].Type)
	}
	if msg, ok := stored[0].Payload.(*protocol.AgentMessagePayload); !ok || msg.Text != "hi" {
		t.Fatalf("durable message = %#v", stored[0].Payload)
	}
}

func TestTurnsAreQueuedInOrder(t *testing.T) {
	p := newScriptProvider()
	h := newTestHost(t, Config{Provider: p})
	if _, err := h.OpenSession(context.Background(), SessionOptions{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	ch := h.Subscribe()
	defer h.Unsubscribe(ch)

	if err := h.Submit(context.Background(), "s1", textInput("first")); err != nil {
		t.Fatal(err)
	}
	<-p.started // first run is live and blocked
	if err := h.Submit(context.Background(), "s1", textInput("second")); err != nil {
		t.Fatal(err)
	}
	if got := h.sessions["s1"].Queued(); got != 1 {
		t.Fatalf("queued = %d, want 1", got)
	}

	p.release <- struct{}{} // finish first
	<-p.started             // second starts
	p.release <- struct{}{} // finish second

	var texts []string
	for _, ev := range collectUntilTwoTurns(t, ch) {
		if ev.Type == protocol.EventTextDelta {
			texts = append(texts, ev.Payload.(protocol.TextDeltaPayload).Delta)
		}
	}
	if len(texts) != 2 || texts[0] != "first" || texts[1] != "second" {
		t.Fatalf("texts = %v, want [first second]", texts)
	}
}

// collectUntilTwoTurns is a small helper kept separate for readability.
func collectUntilTwoTurns(t *testing.T, ch <-chan protocol.Event) []protocol.Event {
	t.Helper()
	var out []protocol.Event
	turns := 0
	timeout := time.After(3 * time.Second)
	for turns < 2 {
		select {
		case ev := <-ch:
			out = append(out, ev)
			if ev.Type == protocol.EventTurnCompleted {
				turns++
			}
		case <-timeout:
			t.Fatalf("timed out after %d events (turns=%d)", len(out), turns)
		}
	}
	return out
}

func TestQueueFull(t *testing.T) {
	p := newScriptProvider()
	h := newTestHost(t, Config{Provider: p, MaxQueue: 1})
	if _, err := h.OpenSession(context.Background(), SessionOptions{ID: "s1"}); err != nil {
		t.Fatal(err)
	}

	if err := h.Submit(context.Background(), "s1", textInput("run")); err != nil {
		t.Fatal(err)
	}
	<-p.started
	if err := h.Submit(context.Background(), "s1", textInput("q1")); err != nil {
		t.Fatal(err)
	}
	if err := h.Submit(context.Background(), "s1", textInput("q2")); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("err = %v, want ErrQueueFull", err)
	}
	p.release <- struct{}{}
}

func TestInterruptDropsQueueAndCallsDriver(t *testing.T) {
	p := newScriptProvider()
	h := newTestHost(t, Config{Provider: p})
	s, err := h.OpenSession(context.Background(), SessionOptions{ID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Submit(context.Background(), "s1", textInput("run")); err != nil {
		t.Fatal(err)
	}
	<-p.started
	if err := h.Submit(context.Background(), "s1", textInput("queued")); err != nil {
		t.Fatal(err)
	}

	if err := h.Interrupt(context.Background(), "s1"); err != nil {
		t.Fatal(err)
	}
	if p.interrupts != 1 {
		t.Fatalf("interrupts = %d, want 1", p.interrupts)
	}
	if got := s.Queued(); got != 0 {
		t.Fatalf("queue = %d, want cleared", got)
	}
	p.release <- struct{}{}
}

func TestUnknownSession(t *testing.T) {
	h := newTestHost(t, Config{})
	if err := h.Submit(context.Background(), "nope", textInput("x")); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("err = %v", err)
	}
	if err := h.Interrupt(context.Background(), "nope"); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("err = %v", err)
	}
	if err := h.Resolve(context.Background(), "nope", "ap", protocol.DecisionDeny, ""); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenSessionRequiresStart(t *testing.T) {
	h, err := New(Config{Provider: newScriptProvider()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.OpenSession(context.Background(), SessionOptions{ID: "s1"}); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("err = %v, want ErrNotStarted", err)
	}
}

func TestOpenSessionRejectsDuplicates(t *testing.T) {
	h := newTestHost(t, Config{})
	if _, err := h.OpenSession(context.Background(), SessionOptions{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.OpenSession(context.Background(), SessionOptions{ID: "s1"}); err == nil {
		t.Fatal("duplicate session id accepted")
	}
}

func TestSessionsAreRecorded(t *testing.T) {
	store := mem.NewStore()
	h := newTestHost(t, Config{Store: store})
	s, err := h.OpenSession(context.Background(), SessionOptions{ID: "s1", Name: "work", Model: "m1"})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := store.Sessions().Get(context.Background(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Name != "work" || rec.Model != "m1" || rec.AgentInstanceID != "main" {
		t.Fatalf("record = %+v", rec)
	}
	if s.ID() != "s1" {
		t.Fatalf("session id = %q", s.ID())
	}
}
