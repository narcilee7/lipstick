package pi

import (
	"context"
	"encoding/json"
	"io"
	"sync"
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

// The frames below are a trimmed recording of a real `pi --mode rpc` run: one
// bash call, then the answer. Before this mapping existed the session log
// contained the answer and none of the actions, and `budget:` was silently
// unenforced because no usage event ever reached the host.
func TestToolCallsAndUsageAreDurable(t *testing.T) {
	stdoutScript := [][]byte{
		[]byte(`{"id":"lip-1","type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}`),
		[]byte(`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"let me look"}}`),
		[]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"checking"}}`),
		[]byte(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"call_1","name":"bash","arguments":{"command":"ls"}}],"usage":{"input":295,"output":62,"cacheRead":1280,"cacheWrite":0,"cost":{"total":0.0004}},"stopReason":"toolUse"}}`),
		[]byte(`{"type":"tool_execution_start","toolCallId":"call_1","toolName":"bash","args":{"command":"ls"}}`),
		[]byte(`{"type":"tool_execution_update","toolCallId":"call_1","toolName":"bash","args":{"command":"ls"},"partialResult":{"content":[{"type":"text","text":"partial"}]}}`),
		[]byte(`{"type":"tool_execution_end","toolCallId":"call_1","toolName":"bash","result":{"content":[{"type":"text","text":"a.txt\nb.txt\n"}]},"isError":false,"durationMs":11}`),
		[]byte(`{"type":"message_end","message":{"role":"toolResult","toolCallId":"call_1","content":[{"type":"text","text":"a.txt\nb.txt\n"}]}}`),
		[]byte(`{"type":"agent_end"}`),
		[]byte(`{"type":"agent_settled"}`),
	}
	player := transcript.NewPlayer(stdoutScript).WithLinger(50 * time.Millisecond)
	stdout, playbackDone := player.Reader()
	defer awaitPlayback(t, playbackDone)

	rt := newRuntime()
	rt.attach(transcript.NewRecorder(io.Discard), stdout)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	sess, err := rt.NewSession(ctx, harness.SessionSpec{ID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := sess.Run(ctx, protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: "list files"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}

	var got []protocol.Event
	for ev := range run.Events() {
		got = append(got, ev)
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}

	// The tool lifecycle is present twice (started, completed), the partial
	// update is not durable, and usage arrives once for the assistant message.
	var calls []protocol.ToolCallPayload
	var usage []protocol.UsagePayload
	var types []protocol.EventType
	for _, ev := range got {
		types = append(types, ev.Type)
		switch ev.Type {
		case protocol.EventToolCall:
			p, ok := protocol.PayloadAs[protocol.ToolCallPayload](ev)
			if !ok {
				t.Fatalf("tool_call payload = %+v", ev.Payload)
			}
			calls = append(calls, p)
		case protocol.EventUsage:
			p, ok := protocol.PayloadAs[protocol.UsagePayload](ev)
			if !ok {
				t.Fatalf("usage payload = %+v", ev.Payload)
			}
			usage = append(usage, p)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("tool_call events = %d, want started + completed (types: %v)", len(calls), types)
	}
	if calls[0].Status != protocol.ToolCallStarted || calls[0].Name != "bash" || string(calls[0].Args) != `{"command":"ls"}` {
		t.Fatalf("started = %+v", calls[0])
	}
	if calls[1].Status != protocol.ToolCallCompleted || calls[1].Result != "a.txt\nb.txt\n" {
		t.Fatalf("completed = %+v", calls[1])
	}
	// The correlation id is what makes the pair navigable in an audit view.
	for _, ev := range got {
		if ev.Type == protocol.EventToolCall && ev.CausedBy != "call_1" {
			t.Fatalf("tool_call caused_by = %q, want the tool call id", ev.CausedBy)
		}
	}
	if len(usage) != 1 {
		t.Fatalf("usage events = %d, want 1 (types: %v)", len(usage), types)
	}
	if usage[0].InputTokens != 295 || usage[0].OutputTokens != 62 || usage[0].CacheRead != 1280 || usage[0].CostUSD != 0.0004 {
		t.Fatalf("usage = %+v", usage[0])
	}

	// The shared assertions: the same rules the other drivers are held to.
	conformance.CheckRunStream(t, got)
	conformance.ToolActivity(t, got)
}

// A failed tool call keeps its output as the error, so a replay shows what the
// model was told rather than an empty result.
func TestFailedToolCallCarriesItsOutput(t *testing.T) {
	ev, ok := convertEvent([]byte(`{"type":"tool_execution_end","toolCallId":"c9","toolName":"bash","result":{"content":[{"type":"text","text":"exit status 1"}]},"isError":true}`))
	if !ok {
		t.Fatal("failed tool call was dropped")
	}
	p, ok := protocol.PayloadAs[protocol.ToolCallPayload](ev)
	if !ok {
		t.Fatalf("payload = %+v", ev.Payload)
	}
	if p.Status != protocol.ToolCallFailed || p.Error != "exit status 1" || p.Result != "" {
		t.Fatalf("payload = %+v", p)
	}
}

// Usage without a provider report must not be invented, and a non-assistant
// message_end must not be counted twice.
func TestUsageIsEmittedOnlyWhenReported(t *testing.T) {
	for _, frame := range []string{
		`{"type":"message_end","message":{"role":"assistant","usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0}}}`,
		`{"type":"message_end","message":{"role":"toolResult","content":[]}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]}}`,
	} {
		if _, ok := convertEvent([]byte(frame)); ok {
			t.Fatalf("mapped a frame with no reported usage: %s", frame)
		}
	}
}

func TestOnExitIsConcurrentAndIdempotent(t *testing.T) {
	rt := newRuntime()
	pending := make(chan response, 1)
	rt.pending["lip-pending"] = pending

	const callers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(callers)
	for range callers {
		go func() {
			defer wg.Done()
			<-start
			rt.onExit(nil)
		}()
	}
	close(start)
	wg.Wait()

	select {
	case <-rt.exited:
	default:
		t.Fatal("exit channel is still open")
	}
	if resp := <-pending; resp.Error != io.EOF.Error() {
		t.Fatalf("pending response error = %q, want %q", resp.Error, io.EOF)
	}
}
