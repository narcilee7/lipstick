package codex

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/harness/conformance"
	"github.com/lipstick-dev/lipstick/internal/transcript"
	"github.com/lipstick-dev/lipstick/internal/transport"
	"github.com/lipstick-dev/lipstick/protocol"
)

// fakeServer is a request-driven app-server stand-in: it records every
// client message and lets the test script responses and notifications in
// lockstep, so no wire record can race ahead of the driver's pending
// registration.
type fakeServer struct {
	messages chan json.RawMessage
	respW    *io.PipeWriter
}

func newFakeServer(t *testing.T, approval ApprovalHandler) (*runtime, *fakeServer) {
	t.Helper()
	reqR, reqW := io.Pipe()
	respR, respW := io.Pipe()

	srv := &fakeServer{
		messages: make(chan json.RawMessage, 32),
		respW:    respW,
	}
	rt := newRuntime("/work", approval)
	rt.connect(transcript.NewRecorder(reqW), respR, nil)

	go func() {
		dec := transport.NewDecoder(reqR)
		for {
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return
			}
			srv.messages <- raw
		}
	}()
	t.Cleanup(func() { respW.Close() })
	return rt, srv
}

func (s *fakeServer) nextMessage(t *testing.T) map[string]any {
	t.Helper()
	select {
	case raw := <-s.messages:
		var msg map[string]any
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		return msg
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for client message")
		return nil
	}
}

func (s *fakeServer) expectRequest(t *testing.T, method string) map[string]any {
	t.Helper()
	for {
		msg := s.nextMessage(t)
		if msg["method"] == "initialized" {
			continue // handshake notification, not a request
		}
		if msg["method"] != method {
			t.Fatalf("request method = %v, want %s (message: %v)", msg["method"], method, msg)
		}
		return msg
	}
}

func (s *fakeServer) send(t *testing.T, line string) {
	t.Helper()
	if _, err := s.respW.Write([]byte(line + "\n")); err != nil {
		t.Fatalf("send: %v", err)
	}
}

func (s *fakeServer) respond(t *testing.T, req map[string]any, result json.RawMessage) {
	t.Helper()
	msg, err := json.Marshal(map[string]any{"id": req["id"], "result": result})
	if err != nil {
		t.Fatal(err)
	}
	s.send(t, string(msg))
}

type sessionResult struct {
	sess harness.BoundSession
	err  error
}

type runResult struct {
	run harness.RunHandle
	err error
}

func TestTurnRun(t *testing.T) {
	rt, srv := newFakeServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	handshakeDone := make(chan error, 1)
	go func() { handshakeDone <- rt.handshake(ctx) }()
	initReq := srv.expectRequest(t, "initialize")
	srv.respond(t, initReq, json.RawMessage(`{"userAgent":"codex","codexHome":"/tmp/codex"}`))
	if err := <-handshakeDone; err != nil {
		t.Fatalf("handshake: %v", err)
	}

	sessCh := make(chan sessionResult, 1)
	go func() {
		s, err := rt.NewSession(ctx, harness.SessionSpec{ID: "s1"})
		sessCh <- sessionResult{s, err}
	}()
	threadReq := srv.expectRequest(t, "thread/start")
	srv.respond(t, threadReq, json.RawMessage(`{"thread":{"id":"thr_1","cwd":"/work"}}`))
	sr := <-sessCh
	if sr.err != nil {
		t.Fatal(sr.err)
	}
	sess := sr.sess
	if ref := sess.Ref(); ref.Driver != "codex" || ref.Value != "thr_1" {
		t.Fatalf("ref = %+v", ref)
	}

	runCh := make(chan runResult, 1)
	go func() {
		r, err := sess.Run(ctx, protocol.Input{Messages: []protocol.Message{{
			Role:    "user",
			Content: []protocol.Block{{Type: protocol.BlockText, Text: "list files"}},
		}}})
		runCh <- runResult{r, err}
	}()
	turnStart := srv.expectRequest(t, "turn/start")
	srv.respond(t, turnStart, json.RawMessage(`{}`))
	rr := <-runCh
	if rr.err != nil {
		t.Fatal(rr.err)
	}
	run := rr.run

	srv.send(t, `{"method":"turn/started","params":{"threadId":"thr_1","turn":{"id":"turn_1"}}}`)
	srv.send(t, `{"method":"item/started","params":{"item":{"id":"item_1","itemType":"commandExecution","command":"ls -la"}}}`)
	srv.send(t, `{"method":"item/agentMessage/delta","params":{"itemId":"item_0","delta":"Let me look."}}`)
	srv.send(t, `{"method":"item/commandExecution/outputDelta","params":{"itemId":"item_1","delta":"total 4\n"}}`)
	srv.send(t, `{"method":"item/completed","params":{"item":{"id":"item_1","itemType":"commandExecution"}}}`)
	srv.send(t, `{"method":"turn/completed","params":{"turn":{"id":"turn_1","status":"completed"}}}`)

	var types []protocol.EventType
	for ev := range run.Events() {
		types = append(types, ev.Type)
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}

	want := []protocol.EventType{
		protocol.EventSystemInit, // synthesized: the contract opens every run with one
		protocol.EventToolCall,   // item/started
		protocol.EventTextDelta,
		protocol.EventProgress,
		protocol.EventToolCall, // item/completed (upsert by item id)
		protocol.EventTurnCompleted,
		// The settled event is session-level; the run stream ends at turn
		// completion (see runwatch). It belongs to Session.Events(), a
		// Host-layer concern.
	}
	if len(types) != len(want) {
		t.Fatalf("events = %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("events = %v, want %v", types, want)
		}
	}

	params, ok := turnStart["params"].(map[string]any)
	if !ok {
		t.Fatalf("turn/start params = %v", turnStart["params"])
	}
	// Codex 0.167 takes a typed input array; "userInput" is the old shape and
	// fails schema validation against the installed binary.
	input, ok := params["input"].([]any)
	if !ok || len(input) != 1 {
		t.Fatalf("turn/start input = %v", params["input"])
	}
	item, _ := input[0].(map[string]any)
	if item["type"] != "text" || item["text"] != "list files" {
		t.Fatalf("input item = %v", item)
	}
}

func TestApprovalFlow(t *testing.T) {
	approved := make(chan protocol.ApprovalRequestPayload, 1)
	rt, srv := newFakeServer(t, func(ctx context.Context, req protocol.ApprovalRequestPayload) protocol.ApprovalDecision {
		approved <- req
		return protocol.DecisionAllowSession
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	handshakeDone := make(chan error, 1)
	go func() { handshakeDone <- rt.handshake(ctx) }()
	initReq := srv.expectRequest(t, "initialize")
	srv.respond(t, initReq, json.RawMessage(`{"userAgent":"codex"}`))
	if err := <-handshakeDone; err != nil {
		t.Fatal(err)
	}

	sessCh := make(chan sessionResult, 1)
	go func() {
		s, err := rt.NewSession(ctx, harness.SessionSpec{ID: "s1"})
		sessCh <- sessionResult{s, err}
	}()
	threadReq := srv.expectRequest(t, "thread/start")
	srv.respond(t, threadReq, json.RawMessage(`{"thread":{"id":"thr_1"}}`))
	sess := (<-sessCh).sess

	runCh := make(chan runResult, 1)
	go func() {
		r, err := sess.Run(ctx, protocol.Input{Messages: []protocol.Message{{
			Role:    "user",
			Content: []protocol.Block{{Type: protocol.BlockText, Text: "clean"}},
		}}})
		runCh <- runResult{r, err}
	}()
	turnReq := srv.expectRequest(t, "turn/start")
	srv.respond(t, turnReq, json.RawMessage(`{}`))
	tr := <-runCh
	run, err := tr.run, tr.err
	if err != nil {
		t.Fatal(err)
	}

	srv.send(t, `{"method":"turn/started","params":{"threadId":"thr_1","turn":{"id":"turn_1"}}}`)
	srv.send(t, `{"id":"sreq_9","method":"serverRequest/approval","params":{"type":"commandExecution","command":"rm -rf dist/","threadId":"thr_1"}}`)
	srv.send(t, `{"method":"turn/completed","params":{"turn":{"id":"turn_1","status":"completed"}}}`)

	var sawRequest bool
	for ev := range run.Events() {
		if ev.Type == protocol.EventApprovalRequest {
			sawRequest = true
		}
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}
	if !sawRequest {
		t.Fatal("approval_request event not surfaced")
	}

	select {
	case req := <-approved:
		if req.ApprovalID != "sreq_9" || req.Title != "rm -rf dist/" {
			t.Fatalf("approval request = %+v", req)
		}
	case <-time.After(2 * time.Second):
		// The policy decision runs asynchronously by design (a slow human
		// must not stall the read loop), so this waits instead of sampling.
		t.Fatal("handler not consulted")
	}

	// The decision must be on the wire, addressed to the request id.
	var got bool
	for !got {
		msg := srv.nextMessage(t)
		if msg["id"] != "sreq_9" {
			continue
		}
		result, ok := msg["result"].(map[string]any)
		if !ok || result["decision"] != "acceptForSession" {
			t.Fatalf("approval response = %v", msg)
		}
		got = true
	}
}

func TestResume(t *testing.T) {
	rt, srv := newFakeServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	handshakeDone := make(chan error, 1)
	go func() { handshakeDone <- rt.handshake(ctx) }()
	initReq := srv.expectRequest(t, "initialize")
	srv.respond(t, initReq, json.RawMessage(`{"userAgent":"codex"}`))
	if err := <-handshakeDone; err != nil {
		t.Fatal(err)
	}

	resumeCh := make(chan sessionResult, 1)
	go func() {
		s, err := rt.Resume(ctx, harness.SessionRef{Driver: "codex", Value: "thr_old"})
		resumeCh <- sessionResult{s, err}
	}()
	resumeReq := srv.expectRequest(t, "thread/resume")
	srv.respond(t, resumeReq, json.RawMessage(`{"thread":{"id":"thr_old"}}`))
	sr := <-resumeCh
	if sr.err != nil {
		t.Fatal(sr.err)
	}
	sess := sr.sess
	if ref := sess.Ref(); ref.Value != "thr_old" {
		t.Fatalf("ref = %+v", ref)
	}
}

// Codex binds a workspace per thread, so a session's workspace must reach
// thread/start even though the app-server process is shared.
func TestNewSessionUsesSessionWorkspace(t *testing.T) {
	rt, srv := newFakeServer(t, nil)
	ctx := context.Background()

	done := make(chan error, 1)
	go func() { done <- rt.handshake(ctx) }()
	initReq := srv.expectRequest(t, "initialize")
	srv.respond(t, initReq, json.RawMessage(`{"userAgent":"codex"}`))
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	sessCh := make(chan error, 1)
	go func() {
		_, err := rt.NewSession(ctx, harness.SessionSpec{
			ID: "s1", WorkDir: "/tmp/agent-world", SystemPrompt: "be careful",
		})
		sessCh <- err
	}()
	req := srv.expectRequest(t, "thread/start")
	params, _ := req["params"].(map[string]any)
	if params["cwd"] != "/tmp/agent-world" {
		t.Fatalf("thread/start cwd = %v, want the session workspace", params["cwd"])
	}
	// The persona travels through Codex's native instructions channel.
	if params["developerInstructions"] != "be careful" {
		t.Fatalf("developerInstructions = %v", params["developerInstructions"])
	}
	srv.respond(t, req, json.RawMessage(`{"thread":{"id":"thr_1"}}`))
	if err := <-sessCh; err != nil {
		t.Fatal(err)
	}
}

func TestCapabilitiesMatchWiring(t *testing.T) {
	conformance.VerifyClaims(t, capabilities, newRuntime("/work", nil), &session{rt: newRuntime("/work", nil), threadID: "t"})
	if capabilities.SessionFork {
		if _, ok := any(&runtime{}).(harness.Forkable); !ok {
			t.Fatal("claims session fork without Forkable")
		}
	}
	if capabilities.SandboxPolicyInjection {
		if _, ok := any(&session{}).(harness.SandboxConfigurable); !ok {
			t.Fatal("claims sandboxPolicy injection without SandboxConfigurable")
		}
	}
}

// The engine is the authority on its own version: the handshake must replace
// the driver's guess.
func TestAbsorbInitializeReadsServerVersion(t *testing.T) {
	rt := newRuntime("/work", nil)
	rt.absorbInitialize(json.RawMessage(`{"serverInfo":{"name":"codex","version":"0.9.1"}}`))
	if rt.version != "0.9.1" {
		t.Fatalf("version = %q", rt.version)
	}
	rt.absorbInitialize(json.RawMessage(`{"version":"0.10.0"}`))
	if rt.version != "0.10.0" {
		t.Fatalf("version = %q", rt.version)
	}
	rt.absorbInitialize(json.RawMessage(`not json`))
	if rt.version != "0.10.0" {
		t.Fatalf("garbage overwrote a known version: %q", rt.version)
	}
}

// A translated sandbox policy travels on turn/start, in the tagged-enum shape
// published by `codex app-server generate-json-schema`.
func TestSandboxPolicyIsSentOnTurnStart(t *testing.T) {
	rt, srv := newFakeServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	handshakeDone := make(chan error, 1)
	go func() { handshakeDone <- rt.handshake(ctx) }()
	initReq := srv.expectRequest(t, "initialize")
	srv.respond(t, initReq, json.RawMessage(`{"userAgent":"codex"}`))
	if err := <-handshakeDone; err != nil {
		t.Fatalf("handshake: %v", err)
	}

	policy := map[string]any{
		"type":          "workspaceWrite",
		"networkAccess": false,
		"writableRoots": []string{"/work"},
	}
	sessCh := make(chan sessionResult, 1)
	go func() {
		s, err := rt.NewSession(ctx, harness.SessionSpec{ID: "s1", Sandbox: policy})
		sessCh <- sessionResult{s, err}
	}()
	threadReq := srv.expectRequest(t, "thread/start")
	srv.respond(t, threadReq, json.RawMessage(`{"thread":{"id":"thr_1","cwd":"/work"}}`))
	sr := <-sessCh
	if sr.err != nil {
		t.Fatal(sr.err)
	}

	runCh := make(chan runResult, 1)
	go func() {
		r, err := sr.sess.Run(ctx, protocol.Input{Messages: []protocol.Message{{
			Role:    "user",
			Content: []protocol.Block{{Type: protocol.BlockText, Text: "go"}},
		}}})
		runCh <- runResult{r, err}
	}()
	turnStart := srv.expectRequest(t, "turn/start")
	params, _ := turnStart["params"].(map[string]any)
	got, ok := params["sandboxPolicy"].(map[string]any)
	if !ok {
		t.Fatalf("turn/start params = %v", params)
	}
	if got["type"] != "workspaceWrite" || got["networkAccess"] != false {
		t.Fatalf("sandboxPolicy = %v", got)
	}
	roots, _ := got["writableRoots"].([]any)
	if len(roots) != 1 || roots[0] != "/work" {
		t.Fatalf("writableRoots = %v", got["writableRoots"])
	}

	srv.respond(t, turnStart, json.RawMessage(`{}`))
	rr := <-runCh
	if rr.err != nil {
		t.Fatal(rr.err)
	}
	srv.send(t, `{"method":"turn/completed","params":{"turn":{"id":"turn_1","status":"completed"}}}`)
	for range rr.run.Events() {
	}
	_, _ = rr.run.Wait()
}

// "allow_session" maps onto Codex's own amendment mechanism: the proposal rides
// on the request, so the driver never invents a parallel policy layer.
func TestDecisionToWireUsesNativeAmendments(t *testing.T) {
	if got := decisionToWire(protocol.DecisionAllowOnce, nil); got != "accept" {
		t.Fatalf("allow_once = %v", got)
	}
	if got := decisionToWire(protocol.DecisionDeny, nil); got != "decline" {
		t.Fatalf("deny = %v", got)
	}

	execOnly := json.RawMessage(`{"proposedExecpolicyAmendment":["git status","git log"]}`)
	got, ok := decisionToWire(protocol.DecisionAllowSession, execOnly).(map[string]any)
	if !ok {
		t.Fatalf("execpolicy decision = %T", decisionToWire(protocol.DecisionAllowSession, execOnly))
	}
	amendment, _ := got["acceptWithExecpolicyAmendment"].(map[string]any)
	rules, _ := amendment["execpolicy_amendment"].([]string)
	if len(rules) != 2 || rules[0] != "git status" {
		t.Fatalf("execpolicy amendment = %v", got)
	}

	netOnly := json.RawMessage(`{"proposedNetworkPolicyAmendment":{"host":"api.example.com","action":"allow"}}`)
	got, ok = decisionToWire(protocol.DecisionAllowSession, netOnly).(map[string]any)
	if !ok {
		t.Fatalf("network decision = %T", got)
	}
	if _, ok := got["applyNetworkPolicyAmendment"]; !ok {
		t.Fatalf("network amendment = %v", got)
	}

	none := decisionToWire(protocol.DecisionAllowSession, json.RawMessage(`{}`))
	if none != "acceptForSession" {
		t.Fatalf("no proposal = %v", none)
	}
}
