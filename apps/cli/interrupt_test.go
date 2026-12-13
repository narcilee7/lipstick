package main

// Ctrl-C is the most common way a turn ends, and it used to end nothing: the
// process died, the engine was never told, the deferred Close never ran, and
// the log had no terminal event. These are the assertions for the replacement.

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/compose"
	"github.com/lipstick-dev/lipstick/harness/fake"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/state"
)

// busySession opens a session on a scripted engine that stays busy long enough
// to be interrupted, and returns it with the state directory its events land in.
func busySession(t *testing.T, delayMs int, prompt string) (*compose.Session, string) {
	t.Helper()
	dir := t.TempDir()
	body := "name: interrupt\nharness: fake\nworkspace: " + filepath.Join(dir, "work") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	driver := fake.New()
	script := fake.ToolTurnScript()
	script[0].Delay = delayMs
	driver.Script = script

	opts := compose.Options{
		AgentDir: dir,
		StateDir: filepath.Join(dir, "state"),
		Prompt:   prompt,
		Provider: driver,
	}
	prep, err := compose.Prepare(opts)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := compose.Start(context.Background(), prep, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close(context.Background()) })
	return sess, opts.StateDir
}

func durableEvents(t *testing.T, stateDir, sessionID string) []protocol.Event {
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

func TestStopAbortsTheTurnAndSaysWhy(t *testing.T) {
	sess, stateDir := busySession(t, 500, "do something")

	deadline := time.Now().Add(3 * time.Second)
	for !sess.Busy() {
		if time.Now().After(deadline) {
			t.Fatal("the scripted run never became busy")
		}
		time.Sleep(5 * time.Millisecond)
	}

	var errOut strings.Builder
	r := runner{
		Out: io.Discard,
		Err: &errOut,
		In:  strings.NewReader(""),
		interrupted: func() string {
			return "interrupted (interrupt)"
		},
	}
	err := r.stop(context.Background(), sess, bufio.NewReader(r.In))
	if !errors.Is(err, errInterrupted) {
		t.Fatalf("stop = %v, want errInterrupted: a killed turn is not a success", err)
	}
	if !strings.Contains(errOut.String(), "interrupted (interrupt)") {
		t.Fatalf("stderr = %q, want a line that says what happened", errOut.String())
	}

	found := false
	for _, ev := range durableEvents(t, stateDir, sess.ID) {
		if ev.Type != protocol.EventSessionState {
			continue
		}
		if p, ok := protocol.PayloadAs[protocol.SessionStatePayload](ev); ok && p.Kind == protocol.SessionAborted {
			found = true
			if p.Detail != "interrupted (interrupt)" {
				t.Fatalf("detail = %q", p.Detail)
			}
		}
	}
	if !found {
		t.Fatal("the interruption was not recorded durably")
	}
}

// A signal that arrives while the turn's last frames are queued is a finished
// run, not a killed one. Reporting failure there would be a lie the user sees
// as a non-zero exit after a complete answer.
func TestStopReportsSuccessWhenTheTurnAlreadyFinished(t *testing.T) {
	sess, _ := busySession(t, 0, "say hi")

	// Drain nothing: the completion is sitting in the event channel.
	deadline := time.Now().Add(3 * time.Second)
	for sess.Busy() {
		if time.Now().After(deadline) {
			t.Fatal("the scripted run never finished")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // let the pump deliver the last frames

	r := runner{Out: io.Discard, Err: io.Discard, In: strings.NewReader("")}
	if err := r.stop(context.Background(), sess, bufio.NewReader(r.In)); err != nil {
		t.Fatalf("stop on a finished turn = %v, want nil", err)
	}
}
