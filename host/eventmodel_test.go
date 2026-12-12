package host

import (
	"context"
	"testing"

	"github.com/lipstick-dev/lipstick/assembly"
	"github.com/lipstick-dev/lipstick/harness/fake"
	"github.com/lipstick-dev/lipstick/protocol"
)

// One user input is one turn: every event it produces shares turn_id, durable
// events advance step, and ephemeral events sit on the step they belong to.
func TestTurnIdentityAndSteps(t *testing.T) {
	ctx := context.Background()
	h, err := New(Config{Provider: fake.New(), Assembler: assembly.New()})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close(ctx) }()

	sess, err := h.OpenSession(ctx, SessionOptions{ID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	events := h.Subscribe()
	defer h.Unsubscribe(events)

	run := func(prompt string) []protocol.Event {
		t.Helper()
		if err := sess.Submit(textInput(prompt)); err != nil {
			t.Fatal(err)
		}
		return drainUntil(t, events, func(ev protocol.Event) bool {
			return ev.Type == protocol.EventTurnCompleted
		})
	}

	first := run("hello")
	if len(first) < 4 {
		t.Fatalf("events = %v", first)
	}
	turnID := first[0].TurnID
	if turnID == "" {
		t.Fatal("no turn id")
	}
	lastStep := 0
	for _, ev := range first {
		if ev.TurnID != turnID {
			t.Fatalf("event %s has turn %q, want %q", ev.Type, ev.TurnID, turnID)
		}
		if ev.Type.Durable() {
			if ev.Step <= lastStep {
				t.Fatalf("durable %s step %d not after %d", ev.Type, ev.Step, lastStep)
			}
			lastStep = ev.Step
			continue
		}
		// Ephemeral events ride the current durable step.
		if ev.Step != lastStep {
			t.Fatalf("ephemeral %s step %d, current durable step %d", ev.Type, ev.Step, lastStep)
		}
	}

	// The context accounting must name the budget it ran under.
	var sawContext bool
	for _, ev := range first {
		if ev.Type != protocol.EventContext {
			continue
		}
		sawContext = true
		p, ok := protocol.PayloadAs[protocol.ContextPayload](ev)
		if !ok || p.BudgetBytes <= 0 {
			t.Fatalf("context payload = %+v", ev.Payload)
		}
	}
	if !sawContext {
		t.Fatal("no context event")
	}

	// A second input is a different turn.
	second := run("again")
	if second[0].TurnID == turnID {
		t.Fatal("second turn reused the first turn id")
	}
}
