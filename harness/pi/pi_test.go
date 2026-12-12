package pi

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/harness/conformance"
	"github.com/lipstick-dev/lipstick/internal/transcript"
	"github.com/lipstick-dev/lipstick/protocol"
)

// awaitPlayback waits for the transcript writer to finish, but never for long:
// if the runtime stops draining stdout, the writer blocks on the pipe forever
// (a real child process would block on its write the same way), and an
// unbounded wait would hang the whole test binary until the 10-minute timeout
// instead of reporting which expectation broke.
func awaitPlayback(t *testing.T, done func() error) {
	t.Helper()
	finished := make(chan error, 1)
	go func() { finished <- done() }()
	select {
	case err := <-finished:
		if err != nil {
			t.Errorf("transcript playback: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("transcript playback blocked: the driver stopped draining stdout")
	}
}

// TestPromptRun drives the wire level with an io.Pipe + transcript playback,
// so no real pi binary is needed.
func TestPromptRun(t *testing.T) {
	stdoutScript := [][]byte{
		[]byte(`{"id":"lip-1","type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}`),
		[]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"hi"}}`),
		[]byte(`{"type":"agent_end"}`),
		[]byte(`{"type":"agent_settled"}`),
	}
	player := transcript.NewPlayer(stdoutScript).WithLinger(50 * time.Millisecond)
	stdout, playbackDone := player.Reader()

	cmds := transcript.NewRecorder(io.Discard)
	rt := newRuntime()
	rt.attach(cmds, stdout)
	defer awaitPlayback(t, playbackDone)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	sess, err := rt.NewSession(ctx, harness.SessionSpec{ID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := sess.Run(ctx, protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: "hello"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}

	var types []protocol.EventType
	for ev := range run.Events() {
		types = append(types, ev.Type)
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}

	// Every run opens with a system_init snapshot (contract), even though Pi
	// has no init frame of its own: the driver synthesizes it.
	want := []protocol.EventType{protocol.EventSystemInit, protocol.EventTextDelta, protocol.EventTurnCompleted}
	if len(types) != len(want) {
		t.Fatalf("events = %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("events = %v, want %v", types, want)
		}
	}

	lines := cmds.Lines()
	if len(lines) != 1 {
		t.Fatalf("sent %d commands, want 1", len(lines))
	}
	var cmd map[string]any
	if err := json.Unmarshal(lines[0], &cmd); err != nil {
		t.Fatal(err)
	}
	if cmd["type"] != "prompt" || cmd["message"] != "hello" || cmd["id"] != "lip-1" {
		t.Fatalf("command = %s", lines[0])
	}
}

func TestDispositionHandled(t *testing.T) {
	stdoutScript := [][]byte{
		[]byte(`{"id":"lip-1","type":"response","command":"prompt","success":true,"data":{"disposition":"handled"}}`),
	}
	player := transcript.NewPlayer(stdoutScript).WithLinger(50 * time.Millisecond)
	stdout, playbackDone := player.Reader()
	defer awaitPlayback(t, playbackDone)

	rt := newRuntime()
	rt.attach(transcript.NewRecorder(io.Discard), stdout)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	sess, _ := rt.NewSession(ctx, harness.SessionSpec{ID: "s1"})
	run, err := sess.Run(ctx, protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: "/some-command"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := run.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if res.StopReason != "handled" {
		t.Fatalf("stop reason = %q, want handled", res.StopReason)
	}
}

func TestProcessExitFailsRun(t *testing.T) {
	pr, pw := io.Pipe()
	rt := newRuntime()
	rt.attach(transcript.NewRecorder(io.Discard), pr)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	sess, _ := rt.NewSession(ctx, harness.SessionSpec{ID: "s1"})
	done := make(chan error, 1)
	go func() {
		// no prompt response will ever arrive; Run must unblock on exit
		_, err := sess.Run(ctx, protocol.Input{Messages: []protocol.Message{{
			Role:    "user",
			Content: []protocol.Block{{Type: protocol.BlockText, Text: "hi"}},
		}}})
		done <- err
	}()

	time.Sleep(50 * time.Millisecond)
	pw.Close()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected error after process exit")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not unblock after process exit")
	}
}

// A capability is a promise the host plans around. Every claim must have a
// backing implementation in this driver, not just exist in the engine.
func TestCapabilitiesMatchWiring(t *testing.T) {
	conformance.VerifyClaims(t, capabilities, newRuntime(), &session{rt: newRuntime()})
	if capabilities.SessionFork {
		if _, ok := any(&runtime{}).(harness.Forkable); !ok {
			t.Fatal("claims session fork without Forkable")
		}
	}
	if capabilities.ModelSwitch {
		if _, ok := any(&runtime{}).(harness.ModelSwitchable); !ok {
			t.Fatal("claims model switch without ModelSwitchable")
		}
	}
	if capabilities.Compaction {
		if _, ok := any(&session{}).(harness.CompactionControl); !ok {
			t.Fatal("claims compaction without CompactionControl")
		}
	}
	if capabilities.SessionResume {
		if _, ok := any(&runtime{}).(harness.Resumable); !ok {
			t.Fatal("claims resume without Resumable")
		}
	}
	if capabilities.Approval != "none" && capabilities.Approval != "" {
		t.Fatal("claims an approval surface this driver does not surface")
	}
}
