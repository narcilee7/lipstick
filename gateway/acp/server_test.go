package acp

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"

	"github.com/lipstick-dev/lipstick/protocol"
)

// fakeHost is the lipstick side: it records what the ingress asked for and
// replays scripted events, so the ACP mapping is tested without a harness.
type fakeHost struct {
	mu          sync.Mutex
	opened      []SessionSpec
	submitted   []protocol.Input
	resolved    []resolveCall
	cancelCalls []string

	bus chan protocol.Event
}

type resolveCall struct {
	sessionID  string
	approvalID string
	decision   protocol.ApprovalDecision
	reason     string
}

func newFakeHost() *fakeHost {
	return &fakeHost{bus: make(chan protocol.Event, 32)}
}

func (h *fakeHost) OpenSession(_ context.Context, spec SessionSpec) (string, error) {
	h.mu.Lock()
	h.opened = append(h.opened, spec)
	h.mu.Unlock()
	return "sess-1", nil
}

func (h *fakeHost) Submit(_ context.Context, sessionID string, in protocol.Input) error {
	h.mu.Lock()
	h.submitted = append(h.submitted, in)
	h.mu.Unlock()
	return nil
}

func (h *fakeHost) Cancel(_ context.Context, sessionID string) error {
	h.mu.Lock()
	h.cancelCalls = append(h.cancelCalls, sessionID)
	h.mu.Unlock()
	return nil
}

func (h *fakeHost) Resolve(_ context.Context, sessionID, approvalID string, decision protocol.ApprovalDecision, reason string) error {
	h.mu.Lock()
	h.resolved = append(h.resolved, resolveCall{sessionID, approvalID, decision, reason})
	h.mu.Unlock()
	return nil
}

func (h *fakeHost) Subscribe() (<-chan protocol.Event, func()) {
	return h.bus, func() {}
}

func (h *fakeHost) ListSessions(context.Context) ([]SessionInfo, error) {
	return []SessionInfo{
		{SessionID: "sess-1", Cwd: "/work"},
		{SessionID: "sess-2", Cwd: "/other"},
	}, nil
}

func (h *fakeHost) emit(events ...protocol.Event) {
	for _, ev := range events {
		h.bus <- ev
	}
}

func (h *fakeHost) calls() (int, int, []resolveCall) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.submitted), len(h.cancelCalls), append([]resolveCall(nil), h.resolved...)
}

// clientPeer answers the reverse calls a real ACP client would receive.
type clientPeer struct {
	mu         sync.Mutex
	updates    []map[string]any
	permission *PermissionResponse
	asked      []PermissionRequest
}

func (p *clientPeer) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	switch req.Method {
	case MethodSessionUpdate:
		var env struct {
			SessionID string         `json:"sessionId"`
			Update    map[string]any `json:"update"`
		}
		if err := decodeParams(req, &env); err == nil {
			p.mu.Lock()
			p.updates = append(p.updates, env.Update)
			p.mu.Unlock()
		}
	case MethodRequestPermission:
		var in PermissionRequest
		_ = decodeParams(req, &in)
		p.mu.Lock()
		p.asked = append(p.asked, in)
		resp := p.permission
		p.mu.Unlock()
		if resp == nil {
			resp = &PermissionResponse{Outcome: PermissionOutcome{Outcome: PermissionOutcomeCancel}}
		}
		_ = conn.Reply(ctx, req.ID, resp)
	default:
		if !req.Notif {
			_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound})
		}
	}
}

func (p *clientPeer) collected() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]map[string]any(nil), p.updates...)
}

// pair wires a server and a client over an in-memory pipe, which is the same
// code path stdio takes.
func pair(t *testing.T, host Host) (*jsonrpc2.Conn, *clientPeer) {
	t.Helper()
	serverSide, clientSide := net.Pipe()
	srv, err := New(host, Implementation{Name: "lipstick", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() { _ = srv.Serve(ctx, serverSide, serverSide) }()

	peer := &clientPeer{}
	conn := jsonrpc2.NewConn(ctx, jsonrpc2.NewPlainObjectStream(clientSide), peer)
	t.Cleanup(func() { _ = conn.Close() })
	return conn, peer
}

func TestInitializeDeclaresOnlyWhatIsWired(t *testing.T) {
	conn, _ := pair(t, newFakeHost())

	var res InitializeResponse
	if err := conn.Call(context.Background(), MethodInitialize, InitializeRequest{
		ProtocolVersion: ProtocolVersion,
		ClientInfo:      &Implementation{Name: "zed"},
	}, &res); err != nil {
		t.Fatal(err)
	}
	if res.ProtocolVersion != ProtocolVersion {
		t.Fatalf("protocol version = %d", res.ProtocolVersion)
	}
	if res.AgentInfo.Name != "lipstick" {
		t.Fatalf("agent info = %+v", res.AgentInfo)
	}
	// session/load is not wired (ADR-0011 A6): declaring it would make editors
	// offer resume and then fail.
	if res.AgentCapabilities.LoadSession {
		t.Fatal("loadSession declared without an implementation")
	}
}

func TestSessionNewCarriesTheWorld(t *testing.T) {
	host := newFakeHost()
	conn, _ := pair(t, host)

	var res NewSessionResponse
	if err := conn.Call(context.Background(), MethodSessionNew, NewSessionRequest{
		Cwd:                   "/work/repo",
		AdditionalDirectories: []string{"/work/shared"},
		SystemPrompt:          json.RawMessage(`"be precise"`),
		McpServers:            json.RawMessage(`[{"name":"github"}]`),
	}, &res); err != nil {
		t.Fatal(err)
	}
	if res.SessionID != "sess-1" {
		t.Fatalf("session id = %q", res.SessionID)
	}
	host.mu.Lock()
	opened := host.opened
	host.mu.Unlock()
	if len(opened) != 1 {
		t.Fatalf("opened %d sessions", len(opened))
	}
	got := opened[0]
	if got.Cwd != "/work/repo" || len(got.ExtraDir) != 1 || got.ExtraDir[0] != "/work/shared" {
		t.Fatalf("world = %+v", got)
	}
	if got.SystemPrompt != "be precise" {
		t.Fatalf("system prompt = %q", got.SystemPrompt)
	}
	if string(got.MCPServers) != `[{"name":"github"}]` {
		t.Fatalf("mcp servers = %s", got.MCPServers)
	}
}

func TestPromptStreamsUpdatesAndReturnsStopReason(t *testing.T) {
	host := newFakeHost()
	conn, peer := pair(t, host)

	if err := conn.Call(context.Background(), MethodSessionNew, NewSessionRequest{Cwd: "/w"}, &NewSessionResponse{}); err != nil {
		t.Fatal(err)
	}

	go host.emit(
		protocol.Event{SessionID: "sess-1", Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "hel"}},
		protocol.Event{SessionID: "sess-1", Type: protocol.EventThoughtDelta, Payload: protocol.TextDeltaPayload{Delta: "thinking"}},
		protocol.Event{SessionID: "sess-1", Type: protocol.EventToolCall, Payload: &protocol.ToolCallPayload{ToolCallID: "tc1", Name: "read_file", Status: protocol.ToolCallRunning}},
		protocol.Event{SessionID: "other", Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "not mine"}},
		protocol.Event{SessionID: "sess-1", Type: protocol.EventUsage, Payload: &protocol.UsagePayload{InputTokens: 5, OutputTokens: 2}},
		protocol.Event{SessionID: "sess-1", Type: protocol.EventTurnCompleted, Payload: &protocol.TurnCompletedPayload{StopReason: "stop"}},
	)

	var res PromptResponse
	err := conn.Call(context.Background(), MethodSessionPrompt, PromptRequest{
		SessionID: "sess-1",
		Prompt:    []ContentBlock{{Type: "text", Text: "hi"}},
	}, &res)
	if err != nil {
		t.Fatal(err)
	}
	if res.StopReason != StopEndTurn {
		t.Fatalf("stop reason = %q", res.StopReason)
	}

	updates := peer.collected()
	if len(updates) != 4 {
		t.Fatalf("updates = %d, want 4 (other session filtered): %+v", len(updates), updates)
	}
	if updates[0]["sessionUpdate"] != "agent_message_chunk" {
		t.Fatalf("first update = %+v", updates[0])
	}
	content, _ := updates[0]["content"].(map[string]any)
	if content["text"] != "hel" {
		t.Fatalf("text chunk = %+v", content)
	}
	if updates[1]["sessionUpdate"] != "agent_thought_chunk" {
		t.Fatalf("second update = %+v", updates[1])
	}
	if updates[2]["sessionUpdate"] != "tool_call_update" || updates[2]["toolCallId"] != "tc1" {
		t.Fatalf("tool update = %+v", updates[2])
	}
	if updates[3]["sessionUpdate"] != "usage_update" {
		t.Fatalf("usage update = %+v", updates[3])
	}

	// The prompt reached the host as canonical input.
	host.mu.Lock()
	submitted := host.submitted
	host.mu.Unlock()
	if len(submitted) != 1 || submitted[0].Messages[0].Content[0].Text != "hi" {
		t.Fatalf("submitted = %+v", submitted)
	}
}

func TestPermissionRoundTripNarrowsAlways(t *testing.T) {
	host := newFakeHost()
	conn, peer := pair(t, host)
	peer.permission = &PermissionResponse{Outcome: PermissionOutcome{Outcome: PermissionOutcomeSelect, OptionID: PermissionAllowAlways}}

	if err := conn.Call(context.Background(), MethodSessionNew, NewSessionRequest{Cwd: "/w"}, &NewSessionResponse{}); err != nil {
		t.Fatal(err)
	}
	done := make(chan PromptResponse, 1)
	go func() {
		var res PromptResponse
		_ = conn.Call(context.Background(), MethodSessionPrompt, PromptRequest{
			SessionID: "sess-1", Prompt: []ContentBlock{{Type: "text", Text: "go"}},
		}, &res)
		done <- res
	}()

	// Wait until the prompt is in flight before the approval arrives: the
	// reverse call only exists because a turn is running.
	deadline := time.Now().Add(2 * time.Second)
	for {
		n, _, _ := host.calls()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("prompt never reached the host")
		}
		time.Sleep(5 * time.Millisecond)
	}
	host.emit(protocol.Event{SessionID: "sess-1", Type: protocol.EventApprovalRequest, Payload: &protocol.ApprovalRequestPayload{
		ApprovalID: "ap-1", Kind: protocol.ApprovalCommandExecution, Title: "rm -rf dist",
	}})

	// The reverse call must reach the client before the turn ends.
	deadline = time.Now().Add(2 * time.Second)
	for {
		peer.mu.Lock()
		n := len(peer.asked)
		peer.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("permission request never reached the client")
		}
		time.Sleep(5 * time.Millisecond)
	}
	host.emit(protocol.Event{SessionID: "sess-1", Type: protocol.EventTurnCompleted, Payload: &protocol.TurnCompletedPayload{}})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("prompt never returned")
	}

	peer.mu.Lock()
	asked := peer.asked
	peer.mu.Unlock()
	if len(asked) != 1 {
		t.Fatalf("permission asked %d times", len(asked))
	}
	if asked[0].SessionID != "sess-1" || len(asked[0].Options) != 4 {
		t.Fatalf("permission request = %+v", asked[0])
	}
	if asked[0].Options[0].Kind != PermissionAllowOnce {
		t.Fatalf("options = %+v", asked[0].Options)
	}

	// allow_always must reach the host as a session-scoped allow, never as an
	// unqualified permission.
	deadline = time.Now().Add(2 * time.Second)
	for {
		_, _, resolved := host.calls()
		if len(resolved) == 1 {
			if resolved[0].decision != protocol.DecisionAllowSession {
				t.Fatalf("decision = %q, want allow_session", resolved[0].decision)
			}
			if resolved[0].approvalID != "ap-1" {
				t.Fatalf("approval id = %q", resolved[0].approvalID)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("host never received the decision")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPermissionFailureRejects(t *testing.T) {
	// No permission responder: the reverse call cancels, and a canceled
	// permission must never become an approval.
	if d, _ := decisionFor(PermissionOutcome{Outcome: PermissionOutcomeCancel}); d != protocol.DecisionCancel {
		t.Fatalf("cancel outcome = %q", d)
	}
	if d, _ := decisionFor(PermissionOutcome{Outcome: PermissionOutcomeSelect, OptionID: "bogus"}); d != protocol.DecisionDeny {
		t.Fatalf("unknown option = %q, want deny", d)
	}
	if d, _ := decisionFor(PermissionOutcome{Outcome: PermissionOutcomeSelect, OptionID: PermissionRejectOnce}); d != protocol.DecisionDeny {
		t.Fatalf("reject_once = %q", d)
	}
}

func TestCancelEndsTurnWithCancelled(t *testing.T) {
	host := newFakeHost()
	conn, _ := pair(t, host)
	if err := conn.Call(context.Background(), MethodSessionNew, NewSessionRequest{Cwd: "/w"}, &NewSessionResponse{}); err != nil {
		t.Fatal(err)
	}

	done := make(chan PromptResponse, 1)
	go func() {
		var res PromptResponse
		_ = conn.Call(context.Background(), MethodSessionPrompt, PromptRequest{
			SessionID: "sess-1", Prompt: []ContentBlock{{Type: "text", Text: "long task"}},
		}, &res)
		done <- res
	}()

	// Wait until the host saw the prompt, then cancel.
	deadline := time.Now().Add(2 * time.Second)
	for {
		n, _, _ := host.calls()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("prompt never reached the host")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := conn.Notify(context.Background(), MethodSessionCancel, CancelNotification{SessionID: "sess-1"}); err != nil {
		t.Fatal(err)
	}
	// Give the notification a moment, then end the turn the way a canceled
	// harness does.
	time.Sleep(50 * time.Millisecond)
	host.emit(protocol.Event{SessionID: "sess-1", Type: protocol.EventTurnCompleted, Payload: &protocol.TurnCompletedPayload{}})

	select {
	case res := <-done:
		if res.StopReason != StopCancelled {
			t.Fatalf("stop reason = %q, want %s", res.StopReason, StopCancelled)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("prompt never returned")
	}
	_, cancelCount, _ := host.calls()
	host.mu.Lock()
	cancelledIDs := host.cancelCalls
	host.mu.Unlock()
	if cancelCount != 1 || len(cancelledIDs) != 1 || cancelledIDs[0] != "sess-1" {
		t.Fatalf("cancel calls = %v", cancelledIDs)
	}
}

func TestPromptRejectsUnknownContent(t *testing.T) {
	// Dropping an unsupported block would send a prompt missing its content.
	_, err := toInput([]ContentBlock{{Type: "audio"}})
	if err == nil {
		t.Fatal("unsupported content accepted")
	}
	if _, err := toInput(nil); err == nil {
		t.Fatal("empty prompt accepted")
	}
}

func TestSessionListFiltersByCwd(t *testing.T) {
	conn, _ := pair(t, newFakeHost())

	var all ListSessionsResponse
	if err := conn.Call(context.Background(), MethodSessionList, ListSessionsRequest{}, &all); err != nil {
		t.Fatal(err)
	}
	if len(all.Sessions) != 2 {
		t.Fatalf("sessions = %+v", all.Sessions)
	}

	// A client filtering by cwd must get only that workspace: cwd is part of
	// a session's identity, not a hint.
	var filtered ListSessionsResponse
	if err := conn.Call(context.Background(), MethodSessionList, ListSessionsRequest{Cwd: "/work"}, &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Sessions) != 1 || filtered.Sessions[0].SessionID != "sess-1" {
		t.Fatalf("filtered = %+v", filtered.Sessions)
	}
}

func TestSessionStatus(t *testing.T) {
	conn, _ := pair(t, newFakeHost())

	var res SessionStatusResponse
	if err := conn.Call(context.Background(), MethodSessionStatus, SessionStatusRequest{SessionID: "sess-1"}, &res); err != nil {
		t.Fatal(err)
	}
	if res.Status != SessionStatusOpen {
		t.Fatalf("status = %q", res.Status)
	}

	// An unknown session is an error: claiming it exists would let a client
	// resume into nothing.
	err := conn.Call(context.Background(), MethodSessionStatus, SessionStatusRequest{SessionID: "nope"}, &res)
	if err == nil {
		t.Fatal("unknown session reported a status")
	}
}
