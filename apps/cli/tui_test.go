package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/apps/cli/internal/pipeline"
	"github.com/lipstick-dev/lipstick/protocol"
)

func textInput(s string) protocol.Input {
	return protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: s}},
	}}}
}

func drainTurn(t *testing.T, events <-chan protocol.Event) []protocol.Event {
	t.Helper()
	var out []protocol.Event
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return out
			}
			out = append(out, ev)
			if ev.Type == protocol.EventTurnCompleted {
				return out
			}
		case <-timeout:
			t.Fatalf("timed out after %d events", len(out))
		}
	}
}

// The shell drives an interactive session through the same pipeline as `run`:
// no prompt at Start, turns submitted by the surface, events flowing back.
func TestTUIControllerDrivesPipelineSession(t *testing.T) {
	dir := definition(t, "fake")
	state := t.TempDir()
	ctx := context.Background()

	opts := pipeline.Options{AgentDir: dir, StateDir: state, Version: "test"}
	prep, err := pipeline.Prepare(opts)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := pipeline.Start(ctx, prep, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	ctrl := tuiController{sess: sess}
	if err := ctrl.Submit(ctx, "ignored-id", textInput("from the shell")); err != nil {
		t.Fatal(err)
	}

	events := drainTurn(t, sess.Events)
	var answer string
	for _, ev := range events {
		if ev.Type == protocol.EventAgentMessage {
			answer = ev.Payload.(*protocol.AgentMessagePayload).Text
		}
	}
	if !strings.Contains(answer, "from the shell") {
		t.Fatalf("answer = %q", answer)
	}
	if err := ctrl.Interrupt(ctx, "ignored-id"); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
}

// The command exists and requires an agent definition.
func TestTUICommandRegistered(t *testing.T) {
	root := newRootCmd()
	var found bool
	for _, c := range root.Commands() {
		if c.Name() == "tui" {
			found = true
			if c.Flags().Lookup("agent") == nil {
				t.Fatal("tui has no --agent flag")
			}
		}
	}
	if !found {
		t.Fatal("tui command is not registered")
	}
}
