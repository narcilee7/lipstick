package compose

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/harness/fake"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/state"
)

func abortAgent(t *testing.T) (string, Options) {
	t.Helper()
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	body := "name: a\nharness: fake\nworkspace: " + work + "\n"
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, Options{AgentDir: dir, StateDir: filepath.Join(dir, "state")}
}

// durable returns the session's events as the log has them, not as the bus
// delivered them: "recorded" is the claim under test.
func durable(t *testing.T, stateDir, sessionID string) []protocol.Event {
	t.Helper()
	db, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	events, err := db.EventLog().Read(context.Background(), sessionID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// A stopped turn must say so. Before this, Ctrl-C left a session whose last
// durable event was whatever was in flight — the same shape as a turn that is
// still running, which is the question an operator actually has.
func TestAbortRecordsWhyTheTurnStopped(t *testing.T) {
	_, opts := abortAgent(t)

	// A scripted engine that stays busy long enough to be interrupted.
	driver := fake.New()
	script := fake.ToolTurnScript()
	script[0].Delay = 400
	driver.Script = script
	opts.Provider = driver
	opts.Prompt = "do something"

	prep, err := Prepare(opts)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := Start(context.Background(), prep, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	deadline := time.Now().Add(3 * time.Second)
	for !sess.sess.Busy() {
		if time.Now().After(deadline) {
			t.Fatal("the scripted run never became busy")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := sess.Abort(context.Background(), "interrupted (interrupt)"); err != nil {
		t.Fatalf("abort: %v", err)
	}

	var aborted *protocol.SessionStatePayload
	for _, ev := range durable(t, opts.StateDir, sess.ID) {
		if ev.Type != protocol.EventSessionState {
			continue
		}
		if p, ok := protocol.PayloadAs[protocol.SessionStatePayload](ev); ok && p.Kind == protocol.SessionAborted {
			aborted = &p
		}
	}
	if aborted == nil {
		t.Fatal("no durable session_state(aborted): a killed turn is indistinguishable from a running one")
	}
	if aborted.Detail != "interrupted (interrupt)" {
		t.Fatalf("detail = %q, want the signal that stopped it", aborted.Detail)
	}
}

// Aborting an idle session must not invent an event: the log is an audit
// trail, not a commentary on keystrokes.
func TestAbortOnAnIdleSessionRecordsNothing(t *testing.T) {
	_, opts := abortAgent(t)
	opts.Provider = fake.New()

	prep, err := Prepare(opts)
	if err != nil {
		t.Fatal(err)
	}
	// No prompt: the session opens idle, which is what the TUI does.
	sess, err := Start(context.Background(), prep, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	if err := sess.Abort(context.Background(), "interrupted"); err != nil {
		t.Fatal(err)
	}
	for _, ev := range durable(t, opts.StateDir, sess.ID) {
		if ev.Type == protocol.EventSessionState {
			t.Fatalf("an idle session recorded %s %+v", ev.Type, ev.Payload)
		}
	}
}

// Abort on a session that never started (the dry-run path builds none) must be
// a no-op rather than a panic: the CLI's stop path cannot know.
func TestAbortWithoutASessionIsSafe(t *testing.T) {
	var s *Session
	if err := s.Abort(context.Background(), "interrupted"); err != nil {
		t.Fatalf("abort on nil: %v", err)
	}
	if err := (&Session{}).Abort(context.Background(), "interrupted"); err != nil {
		t.Fatalf("abort on empty: %v", err)
	}
}
