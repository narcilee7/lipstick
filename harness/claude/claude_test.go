package claude

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/harness/conformance"
	"github.com/lipstick-dev/lipstick/internal/transcript"
	"github.com/lipstick-dev/lipstick/internal/transport"
	"github.com/lipstick-dev/lipstick/protocol"
)

// fakeCLI stands in for the claude process: it captures stdin lines and lets
// the test script stdout lines.
type fakeCLI struct {
	t *testing.T

	args    chan []string        // spawn arguments, one entry per spawn
	input   chan json.RawMessage // decoded stdin lines from the driver
	control chan json.RawMessage // control_request frames, auto-acked unless a test replaces this
	feedW   *io.PipeWriter       // test writes stdout lines here
	waitCh  chan struct{}        // closed by the test to make wait() return
}

func newFakeCLI(t *testing.T) *fakeCLI {
	return &fakeCLI{
		t:       t,
		args:    make(chan []string, 8),
		input:   make(chan json.RawMessage, 32),
		control: make(chan json.RawMessage, 8),
		waitCh:  make(chan struct{}),
	}
}

func (f *fakeCLI) spawn(extraArgs []string) (io.WriteCloser, io.Reader, func() error, error) {
	reqR, reqW := io.Pipe()
	respR, respW := io.Pipe()
	f.feedW = respW
	f.args <- extraArgs

	rec := transcript.NewRecorder(reqW)
	go func() {
		dec := transport.NewDecoder(reqR)
		for {
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return
			}
			// The driver declares host-side control support on spawn and waits
			// for an ack (bounded). Acknowledge here so tests exercise the
			// turn, not the handshake; the frame is kept for assertions.
			var head struct {
				Type      string `json:"type"`
				RequestID string `json:"request_id"`
			}
			_ = json.Unmarshal(raw, &head)
			if head.Type == "control_request" {
				f.control <- raw
				resp, _ := json.Marshal(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype": "success", "request_id": head.RequestID, "response": map[string]any{},
					},
				})
				_, _ = respW.Write(append(resp, '\n'))
				continue
			}
			f.input <- raw
		}
	}()

	wait := func() error {
		<-f.waitCh
		return nil
	}
	return writeCloser{rec}, respR, wait, nil
}

func (f *fakeCLI) send(t *testing.T, line string) {
	t.Helper()
	if _, err := f.feedW.Write([]byte(line + "\n")); err != nil {
		t.Fatalf("send: %v", err)
	}
}

func (f *fakeCLI) expectInput(t *testing.T) map[string]any {
	t.Helper()
	select {
	case raw := <-f.input:
		var msg map[string]any
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		return msg
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for driver stdin message")
		return nil
	}
}

// writeCloser adapts the recorder (used to capture driver writes) to
// io.WriteCloser; Close is a no-op for the test double.
type writeCloser struct{ w io.Writer }

func (c writeCloser) Write(p []byte) (int, error) { return c.w.Write(p) }
func (writeCloser) Close() error                  { return nil }

func newTestRuntime(cli *fakeCLI) *runtime {
	rt := newRuntime(Options{Path: "claude"}, "/work")
	rt.spawnFn = cli.spawn
	if err := rt.spawn(); err != nil {
		panic(err)
	}
	return rt
}

func TestRun(t *testing.T) {
	cli := newFakeCLI(t)
	rt := newTestRuntime(cli)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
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

	msg := cli.expectInput(t)
	if msg["type"] != "user" {
		t.Fatalf("stdin message = %v", msg)
	}
	inner := msg["message"].(map[string]any)
	content := inner["content"].([]any)
	first := content[0].(map[string]any)
	if first["type"] != "text" || first["text"] != "hello" {
		t.Fatalf("content = %v", content)
	}

	cli.send(t, `{"type":"system","subtype":"init","session_id":"sess_1","model":"claude-sonnet-4-6","tools":[]}`)
	cli.send(t, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Hi!"}]}}`)
	cli.send(t, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"Bash","input":{"command":"ls"}}]}}`)
	cli.send(t, `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"file.txt"}]}}`)
	cli.send(t, `{"type":"result","subtype":"success","session_id":"sess_1","total_cost_usd":0.01,"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":50,"cache_creation_input_tokens":10}}`)

	var types []protocol.EventType
	for ev := range run.Events() {
		types = append(types, ev.Type)
	}
	res, err := run.Wait()
	if err != nil {
		t.Fatal(err)
	}

	want := []protocol.EventType{
		protocol.EventSystemInit,
		protocol.EventTextDelta,
		protocol.EventToolCall, // tool_use
		protocol.EventToolCall, // tool_result (upsert by tool_use_id)
		protocol.EventUsage,
		protocol.EventTurnCompleted,
	}
	if len(types) != len(want) {
		t.Fatalf("events = %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("events = %v, want %v", types, want)
		}
	}
	if res.StopReason != "stop" {
		t.Fatalf("stop reason = %q", res.StopReason)
	}
	if ref := sess.Ref(); ref.Value != "sess_1" || ref.Driver != "claude-code" {
		t.Fatalf("ref = %+v", ref)
	}
}

type immediateCLI struct {
	rt *runtime
}

func (c *immediateCLI) Write(p []byte) (int, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(p, &head); err != nil {
		return 0, err
	}
	if head.Type == "user" {
		for _, raw := range []json.RawMessage{
			[]byte(`{"type":"system","subtype":"init","session_id":"fast","model":"m"}`),
			[]byte(`{"type":"result","subtype":"success","session_id":"fast","usage":{}}`),
		} {
			for _, ev := range convert(raw, c.rt.captureSessionID, c.rt.version, c.rt.caps, nil) {
				c.rt.bus.Publish(ev)
			}
		}
		close(c.rt.exited)
	}
	return len(p), nil
}

func TestRunSubscribesBeforeImmediateResponse(t *testing.T) {
	rt := newRuntime(Options{Path: "claude"}, "/work")
	rt.enc = transport.NewEncoder(&immediateCLI{rt: rt})
	sess := &session{rt: rt}

	run, err := sess.Run(context.Background(), protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: "hello"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	var initialized, completed bool
	for ev := range run.Events() {
		switch ev.Type {
		case protocol.EventSystemInit:
			initialized = true
		case protocol.EventTurnCompleted:
			completed = true
		}
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}
	if !initialized || !completed {
		t.Fatalf("immediate response events lost: initialized=%v completed=%v", initialized, completed)
	}
}

func TestInterrupt(t *testing.T) {
	cli := newFakeCLI(t)
	rt := newTestRuntime(cli)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, _ := rt.NewSession(ctx, harness.SessionSpec{ID: "s1"})
	if err := sess.(harness.Interruptible).Interrupt(ctx); err != nil {
		t.Fatal(err)
	}
	msg := cli.expectInput(t)
	if msg["type"] != "interrupt" {
		t.Fatalf("interrupt message = %v", msg)
	}
}

func TestResumeRespawns(t *testing.T) {
	cli := newFakeCLI(t)
	rt := newTestRuntime(cli)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resumeCh := make(chan error, 1)
	go func() {
		_, err := rt.Resume(ctx, harness.SessionRef{Driver: "claude-code", Value: "sess_old"})
		resumeCh <- err
	}()

	// Drain the initial spawn's args so the next read is the resume spawn.
	select {
	case initial := <-cli.args:
		if len(initial) != 0 {
			t.Fatalf("initial spawn args = %v, want none", initial)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("initial spawn not observed")
	}

	// Resume closes the old stdin; the test makes wait() return so the
	// exited signal fires and the replacement spawns.
	time.Sleep(50 * time.Millisecond)
	close(cli.waitCh)

	var spawnArgs []string
	select {
	case spawnArgs = <-cli.args:
	case <-time.After(2 * time.Second):
		t.Fatal("replacement process not spawned")
	}
	found := false
	for _, a := range spawnArgs {
		if a == "sess_old" {
			found = true
		}
	}
	if !found {
		t.Fatalf("spawn args = %v, want --resume sess_old", spawnArgs)
	}

	select {
	case err := <-resumeCh:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Resume did not return")
	}
}

// Binder-produced arguments (--bare, --append-system-prompt) are definition
// level: they must reach the CLI process, or the projection never happens.
func TestStartAppliesBinderArguments(t *testing.T) {
	var gotArgs []string
	spawned := make(chan []string, 1)

	// Replace the spawn function through a runtime built the same way Start
	// builds it, then assert the argv the real spawn would produce.
	rt := newRuntime(Options{Path: "claude", Args: []string{"--bare", "--append-system-prompt", "you are careful"}}, "/world")
	rt.env = map[string]string{"GIT_AUTHOR_NAME": "lipstick"}
	rt.spawnFn = func(extraArgs []string) (io.WriteCloser, io.Reader, func() error, error) {
		gotArgs = append([]string{}, extraArgs...)
		spawned <- gotArgs
		// Never used: the assertion only needs the argv decision.
		return nopWriteCloser{}, strings.NewReader(""), func() error { return nil }, nil
	}
	if err := rt.spawn(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-spawned:
	case <-time.After(time.Second):
		t.Fatal("spawn was not called")
	}
	if len(gotArgs) != 0 {
		t.Fatalf("spawn extras = %v, want none (definition args come from opts)", gotArgs)
	}
	// The argv the process receives is built by spawnReal from opts.Args;
	// assert the merge logic instead of the process.
	args := rt.argv(nil)
	for _, want := range []string{"--bare", "--append-system-prompt", "you are careful"} {
		if !contains(args, want) {
			t.Fatalf("argv = %v, missing %q", args, want)
		}
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }

func TestCapabilitiesMatchWiring(t *testing.T) {
	conformance.VerifyClaims(t, capabilities, newRuntime(Options{Path: "claude"}, "/work"), &session{rt: newRuntime(Options{Path: "claude"}, "/work")})
	if capabilities.SessionFork {
		t.Fatal("claims session fork without Forkable")
	}
	// The intercept path exists and is tested (TestApprovalIntercepted), but
	// the real CLI does not route permissions to it, so the public claim stays
	// "none". Under-claiming is recoverable; over-claiming misleads callers.
	if capabilities.Approval != "none" && capabilities.Approval != "" {
		t.Fatalf("approval claim = %q, want none (unproven end to end)", capabilities.Approval)
	}
	if !capabilities.SessionResume {
		t.Fatal("under-claims resume, which the driver implements")
	}
}

// The init frame is synthesized by the driver; it must carry the probed
// version and the wired capabilities, and use the pointer payload shape that
// replay produces.
func TestSystemInitCarriesVersionAndCaps(t *testing.T) {
	raw := json.RawMessage(`{"type":"system","subtype":"init","session_id":"s1","model":"m"}`)
	evs := convertMessage(raw, func(string) {}, "2.1.0", capabilities)
	if len(evs) != 1 || evs[0].Type != protocol.EventSystemInit {
		t.Fatalf("events = %+v", evs)
	}
	p, ok := evs[0].Payload.(*protocol.SystemInitPayload)
	if !ok {
		t.Fatalf("payload type = %T", evs[0].Payload)
	}
	if p.HarnessVersion != "2.1.0" || p.Model != "m" {
		t.Fatalf("payload = %+v", p)
	}
	if !p.Capabilities["streaming"] || p.Capabilities["session_fork"] {
		t.Fatalf("capability snapshot = %v", p.Capabilities)
	}
}

// The driver must hand permission decisions to the host, not to the engine: the
// turn blocks until we answer, so a wrong reply silently approves a tool call.
func TestApprovalIntercepted(t *testing.T) {
	cli := newFakeCLI(t)
	granted := make(chan protocol.ApprovalRequestPayload, 1)
	rt := newRuntime(Options{
		Path: "claude",
		Approval: func(_ context.Context, req protocol.ApprovalRequestPayload) protocol.ApprovalDecision {
			granted <- req
			return protocol.DecisionAllowOnce
		},
	}, "/work")
	rt.spawnFn = cli.spawn
	if err := rt.spawn(); err != nil {
		t.Fatal(err)
	}

	// The handshake happened at spawn and was auto-acked by the fake CLI.
	select {
	case raw := <-cli.control:
		var frame struct {
			Request struct {
				Subtype string `json:"subtype"`
			} `json:"request"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Request.Subtype != "initialize" {
			t.Fatalf("first control request = %q, want initialize", frame.Request.Subtype)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("driver never declared control support")
	}

	sess, err := rt.NewSession(context.Background(), harness.SessionSpec{ID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := sess.Run(context.Background(), protocol.Input{Messages: []protocol.Message{{
		Role: "user", Content: []protocol.Block{{Type: protocol.BlockText, Text: "go"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = run.Cancel(context.Background()) }()

	// The engine asks; the driver must consult the host.
	cli.send(t, `{"type":"control_request","request_id":"perm-1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"}}}`)

	select {
	case req := <-granted:
		if req.ApprovalID != "perm-1" || req.Title != "Bash" {
			t.Fatalf("approval request = %+v", req)
		}
		if string(req.Detail) != `{"command":"ls"}` {
			t.Fatalf("detail = %s", req.Detail)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("host was never consulted about the permission request")
	}

	// And the decision must go back on the wire, addressed to the request id.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case raw := <-cli.input:
			var frame struct {
				Type     string `json:"type"`
				Response struct {
					Subtype   string `json:"subtype"`
					RequestID string `json:"request_id"`
					Response  struct {
						Behavior string `json:"behavior"`
					} `json:"response"`
				} `json:"response"`
			}
			if err := json.Unmarshal(raw, &frame); err != nil {
				continue
			}
			if frame.Type != "control_response" {
				continue
			}
			if frame.Response.RequestID != "perm-1" {
				t.Fatalf("response for %q, want perm-1", frame.Response.RequestID)
			}
			if frame.Response.Response.Behavior != "allow" {
				t.Fatalf("behavior = %q, want allow", frame.Response.Response.Behavior)
			}
			return
		case <-deadline:
			t.Fatal("driver never answered the permission request")
		}
	}
}

// Without a handler the driver must deny: silence is not consent.
func TestApprovalWithoutHandlerDenies(t *testing.T) {
	cli := newFakeCLI(t)
	rt := newTestRuntime(cli)
	sess, err := rt.NewSession(context.Background(), harness.SessionSpec{ID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := sess.Run(context.Background(), protocol.Input{Messages: []protocol.Message{{
		Role: "user", Content: []protocol.Block{{Type: protocol.BlockText, Text: "go"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = run.Cancel(context.Background()) }()

	cli.send(t, `{"type":"control_request","request_id":"perm-2","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{}}}`)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case raw := <-cli.input:
			var frame struct {
				Type     string `json:"type"`
				Response struct {
					RequestID string `json:"request_id"`
					Response  struct {
						Behavior string `json:"behavior"`
					} `json:"response"`
				} `json:"response"`
			}
			if err := json.Unmarshal(raw, &frame); err != nil || frame.Type != "control_response" {
				continue
			}
			if frame.Response.Response.Behavior != "deny" {
				t.Fatalf("behavior = %q, want deny", frame.Response.Response.Behavior)
			}
			return
		case <-deadline:
			t.Fatal("driver never answered the permission request")
		}
	}
}

// Names on the wire vs names in the log. Claude reaches lipstick's own tools
// through an MCP server called "lipstick", so they arrive as
// `mcp__lipstick__ws__fs_read`; every other surface (policy rules, connector
// prefixes, the other drivers) calls that `ws__fs_read`. A driver that passes
// the engine's spelling through makes approval rules silently stop matching,
// which is why this is tested rather than normalised by eye.
func TestToolNamesAreCanonical(t *testing.T) {
	cases := map[string]string{
		"Bash":                                "bash",
		"Read":                                "Read",
		"mcp__lipstick__ws__fs_read":          "ws__fs_read",
		"mcp__lipstick__github__create_issue": "github__create_issue",
		// A server the user configured outside lipstick keeps its namespace:
		// claiming it as ours would make an approval rule look like it covers
		// a tool it does not.
		"mcp__web-reader__webReader": "mcp__web-reader__webReader",
	}
	for in, want := range cases {
		if got := canonicalToolName(in); got != want {
			t.Errorf("canonicalToolName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Recorded frames from a 2.1.318 run. The completion frame carries only the
// tool_use id, and the result may be a string or a block array — both shapes
// appeared in the same session.
func TestToolLifecycleFromRecordedFrames(t *testing.T) {
	names := map[string]string{}

	started := []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"call_1","name":"mcp__lipstick__ws__fs_write","input":{"path":"a.txt","content":"x"}}]}}`)
	evs := convert(started, func(string) {}, "2.1.318", capabilities, names)
	if len(evs) != 1 || evs[0].Type != protocol.EventToolCall {
		t.Fatalf("events = %+v", evs)
	}
	p, _ := protocol.PayloadAs[protocol.ToolCallPayload](evs[0])
	if p.Name != "ws__fs_write" || p.Status != protocol.ToolCallStarted || evs[0].CausedBy != "call_1" {
		t.Fatalf("started = %+v caused_by=%q", p, evs[0].CausedBy)
	}

	// String content: the log line must be the text, not JSON with quotes.
	completed := []byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok","is_error":false}]}}`)
	evs = convert(completed, func(string) {}, "2.1.318", capabilities, names)
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	p, _ = protocol.PayloadAs[protocol.ToolCallPayload](evs[0])
	if p.Name != "ws__fs_write" || p.Result != "ok" || p.Status != protocol.ToolCallCompleted {
		t.Fatalf("completed = %+v", p)
	}
	if evs[0].CausedBy != "call_1" {
		t.Fatalf("caused_by = %q", evs[0].CausedBy)
	}
	// The entry is consumed: a long session must not accumulate one string per
	// tool call.
	if len(names) != 0 {
		t.Fatalf("tool name table kept %d entries", len(names))
	}

	// Block-array content, and a failure the engine already decided.
	failed := []byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call_2","is_error":true,"content":[{"type":"text","text":"exit 1"},{"type":"image","source":{}}]}]}}`)
	evs = convert(failed, func(string) {}, "2.1.318", capabilities, names)
	p, _ = protocol.PayloadAs[protocol.ToolCallPayload](evs[0])
	if p.Status != protocol.ToolCallFailed || p.Error != "exit 1\n[image]" || p.Result != "" {
		t.Fatalf("failed = %+v", p)
	}
}

// Thinking blocks are the model's reasoning, not its answer.
func TestThinkingBlocksAreThoughtDeltas(t *testing.T) {
	raw := []byte(`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"considering the file"}]}}`)
	evs := convert(raw, func(string) {}, "2.1.318", capabilities, nil)
	if len(evs) != 1 || evs[0].Type != protocol.EventThoughtDelta {
		t.Fatalf("events = %+v", evs)
	}
	p, _ := protocol.PayloadAs[protocol.TextDeltaPayload](evs[0])
	if p.Delta != "considering the file" {
		t.Fatalf("delta = %q", p.Delta)
	}
}

// The recorded frames of one full turn, pushed through the converter in wire
// order and then through the shared assertions. This is the Claude-shaped
// version of "the run performed an action and paid for it": tool_use →
// tool_result → result(usage), with the names an approval rule can match.
func TestRecordedTurnSatisfiesTheConformanceChecks(t *testing.T) {
	names := map[string]string{}
	frames := []string{
		`{"type":"system","subtype":"init","session_id":"s-1","model":"MiniMax-M3"}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"look first"},{"type":"tool_use","id":"call_1","name":"mcp__lipstick__ws__fs_read","input":{"path":"a.txt"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call_1","content":"pong","is_error":false}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"it says pong"}]}}`,
		`{"type":"result","subtype":"success","session_id":"s-1","usage":{"input_tokens":11648,"output_tokens":283,"cache_read_input_tokens":11008,"cache_creation_input_tokens":0},"total_cost_usd":0.0708}`,
	}
	var events []protocol.Event
	for _, f := range frames {
		events = append(events, convert(json.RawMessage(f), func(string) {}, "2.1.318", capabilities, names)...)
	}

	conformance.CheckRunStream(t, events)
	conformance.ToolActivity(t, events)

	// And the specific Claude-only rule: the tool name is the one policy uses.
	for _, ev := range events {
		if ev.Type != protocol.EventToolCall {
			continue
		}
		p, _ := protocol.PayloadAs[protocol.ToolCallPayload](ev)
		if p.Name != "ws__fs_read" {
			t.Fatalf("tool name = %q, want the canonical name", p.Name)
		}
	}
}
