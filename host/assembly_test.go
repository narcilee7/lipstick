package host

import (
	"context"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/assembly"
	"github.com/lipstick-dev/lipstick/harness/fake"
	"github.com/lipstick-dev/lipstick/protocol"
)

type fixedProvider struct{ frags []assembly.Fragment }

func (p fixedProvider) Name() string { return "test" }
func (p fixedProvider) Contribute(context.Context, assembly.Turn) ([]assembly.Fragment, error) {
	return p.frags, nil
}

// The assembled world-state must reach the harness as part of the prompt and
// be auditable as an event. Without both halves the context layer is either
// invisible to the model or unexplainable to a human.
func TestAssemblyReachesPromptAndLog(t *testing.T) {
	asm := assembly.New(fixedProvider{frags: []assembly.Fragment{
		{Source: "memory", Priority: 80, Text: "the user prefers terse answers"},
	}})

	h, err := New(Config{Provider: fake.New(), Assembler: asm})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close(context.Background()) }()

	sess, err := h.OpenSession(context.Background(), SessionOptions{ID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	events := h.Subscribe()
	defer h.Unsubscribe(events)

	if err := sess.Submit(textInput("hi")); err != nil {
		t.Fatal(err)
	}
	got := drainUntil(t, events, func(ev protocol.Event) bool {
		return ev.Type == protocol.EventTurnCompleted
	})

	var ctxPayload *protocol.ContextPayload
	var answer string
	for _, ev := range got {
		switch ev.Type {
		case protocol.EventContext:
			p, ok := ev.Payload.(*protocol.ContextPayload)
			if !ok {
				t.Fatalf("context payload type %T", ev.Payload)
			}
			ctxPayload = p
		case protocol.EventAgentMessage:
			answer = ev.Payload.(*protocol.AgentMessagePayload).Text
		}
	}
	if ctxPayload == nil {
		t.Fatal("no context event")
	}
	if len(ctxPayload.Sources) != 1 || ctxPayload.Sources[0] != "memory" {
		t.Fatalf("sources = %v", ctxPayload.Sources)
	}
	if !strings.Contains(answer, "<world-state>") || !strings.Contains(answer, "terse answers") {
		t.Fatalf("prompt did not carry the assembled context: %q", answer)
	}
	if !strings.Contains(answer, "hi") {
		t.Fatalf("user text was lost: %q", answer)
	}
}
