package codex

import (
	"context"
	"encoding/json"
	"io"
	"sync"

	"github.com/sourcegraph/jsonrpc2"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/eventbus"
	"github.com/lipstick-dev/lipstick/protocol"
)

const methodApproval = "serverRequest/approval"

type runtime struct {
	// version/model are reported in the run's system_init snapshot.
	version string
	model   string
	// caps is the effective set after negotiation; newRuntime starts from the
	// driver's wired set and handshake may narrow it.
	caps harness.CapabilitySet

	cwd      string
	approval ApprovalHandler

	conn   *jsonrpc2.Conn
	bus    *eventbus.Bus
	exited chan struct{}

	mu     sync.Mutex
	turnID string
}

func newRuntime(cwd string, approval ApprovalHandler) *runtime {
	return &runtime{
		cwd:      cwd,
		approval: approval,
		caps:     capabilities,
		bus:      eventbus.New(),
		exited:   make(chan struct{}),
	}
}

// connect wires the runtime to an app-server stream. Used by Start with
// process pipes and by tests with io.Pipe pairs.
func (r *runtime) connect(stdin io.Writer, stdout io.Reader, closer func() error) {
	stream := &rwc{r: stdout, w: stdin, closer: closer}
	r.conn = jsonrpc2.NewConn(context.Background(), jsonrpc2.NewPlainObjectStream(stream), handler{r: r})
	go func() {
		<-r.conn.DisconnectNotify()
		r.onExit()
	}()
}

// handshake performs the two-step initialize/initialized exchange.
func (r *runtime) handshake(ctx context.Context) error {
	var init json.RawMessage
	if err := r.conn.Call(ctx, "initialize", map[string]any{
		"clientInfo": map[string]any{"name": "lipstick", "version": "0.1.0"},
		"capabilities": map[string]any{
			"experimentalApi":           true,
			"optOutNotificationMethods": []string{},
		},
	}, &init); err != nil {
		return err
	}
	r.absorbInitialize(init)
	return r.conn.Notify(ctx, "initialized", map[string]any{})
}

// absorbInitialize reads the server's identity from the handshake. The engine
// is the authority on its own version; a driver that hardcodes it is reporting
// wishful thinking (the run's system_init would carry a version nobody runs).
func (r *runtime) absorbInitialize(raw json.RawMessage) {
	var info struct {
		Version    string `json:"version"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return
	}
	switch {
	case info.ServerInfo.Version != "":
		r.version = info.ServerInfo.Version
	case info.Version != "":
		r.version = info.Version
	}
}

func (r *runtime) Capabilities() harness.CapabilitySet { return r.caps }

func (r *runtime) NewSession(ctx context.Context, spec harness.SessionSpec) (harness.BoundSession, error) {
	// Codex binds a workspace per thread, so a session can point at its own
	// directory even though the app-server process is shared.
	cwd := r.cwd
	if spec.WorkDir != "" {
		cwd = spec.WorkDir
	}
	params := map[string]any{"cwd": cwd}
	if spec.Model != "" {
		params["model"] = spec.Model
		r.model = spec.Model
	}
	if spec.SystemPrompt != "" {
		// Native channel: developerInstructions outranks AGENTS.md, so the
		// persona does not have to be smuggled in as prose the model may skip.
		params["developerInstructions"] = spec.SystemPrompt
	}
	var res json.RawMessage
	if err := r.conn.Call(ctx, "thread/start", params, &res); err != nil {
		return nil, err
	}
	// The response is authoritative about which model the thread runs: when the
	// definition names none, Codex picks one, and system_init has to report what
	// is actually running rather than an empty string (ADR-0014).
	if m := modelFrom(res); m != "" {
		r.mu.Lock()
		r.model = m
		r.mu.Unlock()
	}
	threadID := threadIDFrom(res)
	if threadID == "" {
		return nil, errNoThreadID
	}
	return &session{rt: r, threadID: threadID, sandbox: spec.Sandbox}, nil
}

func (r *runtime) Resume(ctx context.Context, ref harness.SessionRef) (harness.BoundSession, error) {
	var res json.RawMessage
	if err := r.conn.Call(ctx, "thread/resume", map[string]any{"threadId": ref.Value}, &res); err != nil {
		return nil, err
	}
	return &session{rt: r, threadID: ref.Value}, nil
}

func (r *runtime) Close(ctx context.Context) error {
	return r.conn.Close()
}

func (r *runtime) onExit() {
	select {
	case <-r.exited:
		return
	default:
	}
	r.bus.CloseAll()
	close(r.exited)
}

func (r *runtime) currentTurnID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.turnID
}

var _ harness.Runtime = (*runtime)(nil)
var _ harness.Resumable = (*runtime)(nil)

var errNoThreadID = &jsonrpc2.Error{Code: -32000, Message: "codex: thread/start returned no thread id"}

func threadIDFrom(res json.RawMessage) string {
	var out struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return ""
	}
	if out.Thread.ID != "" {
		return out.Thread.ID
	}
	return out.ID
}

// modelFrom reads ThreadStartResponse.model.
func modelFrom(res json.RawMessage) string {
	var out struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return ""
	}
	return out.Model
}

// handler routes wire callbacks into the runtime. Notifications are handled
// inline so item lifecycle ordering is preserved; approval decisions run
// asynchronously and reply when decided, so a slow policy never stalls the
// read loop for other sessions sharing this app-server process.
type handler struct{ r *runtime }

func (h handler) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Notif {
		h.handleNotification(req.Method, *req.Params)
		return
	}
	if req.Method != methodApproval {
		_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "method not found: " + req.Method})
		return
	}
	// Surface the request inline so it keeps its place in the wire order;
	// only the decision (which may wait on a human) runs asynchronously.
	// Publishing the request from the goroutine could race a turn/completed
	// that ends the run's event stream, dropping the approval silently —
	// the gateway would then never render a prompt the user must answer.
	approvalReq := h.r.publishApprovalRequest(req)
	go h.r.decideApproval(ctx, conn, req, approvalReq)
}

func (h handler) handleNotification(method string, params json.RawMessage) {
	if method == "turn/started" {
		var p struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if err := json.Unmarshal(params, &p); err == nil && p.Turn.ID != "" {
			h.r.mu.Lock()
			h.r.turnID = p.Turn.ID
			h.r.mu.Unlock()
		}
	}
	if method == "turn/completed" {
		h.r.bus.Publish(protocol.Event{
			Type:    protocol.EventTurnCompleted,
			Payload: protocol.TurnCompletedPayload{StopReason: "stop"},
		})
		// Codex has no settled event; a completed turn settles the session.
		h.r.bus.Publish(protocol.Event{
			Type:    protocol.EventSessionState,
			Payload: protocol.SessionStatePayload{Kind: protocol.SessionSettled},
		})
		return
	}
	if ev, ok := convertNotification(method, params); ok {
		h.r.bus.Publish(ev)
	}
}

// publishApprovalRequest converts a server-initiated request into a durable
// event and publishes it synchronously, preserving wire order.
func (r *runtime) publishApprovalRequest(req *jsonrpc2.Request) protocol.ApprovalRequestPayload {
	var p struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		ItemID  string `json:"itemId"`
	}
	if req.Params != nil {
		_ = json.Unmarshal(*req.Params, &p)
	}
	approvalReq := protocol.ApprovalRequestPayload{
		ApprovalID: jsonIDString(req.ID),
		Kind:       protocol.ApprovalCommandExecution,
		Title:      p.Command,
		Detail:     *req.Params,
	}
	r.bus.Publish(protocol.Event{
		Type:     protocol.EventApprovalRequest,
		Payload:  approvalReq,
		CausedBy: p.ItemID, // the command/item that needed permission
	})
	return approvalReq
}

// decideApproval waits for the policy decision and replies to the peer.
func (r *runtime) decideApproval(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request, approvalReq protocol.ApprovalRequestPayload) {
	decision := protocol.DecisionDeny
	if r.approval != nil {
		decision = r.approval(ctx, approvalReq)
	}
	r.bus.Publish(protocol.Event{
		Type:    protocol.EventApprovalResolved,
		Payload: protocol.ApprovalResolvedPayload{ApprovalID: approvalReq.ApprovalID, Decision: decision},
	})
	_ = conn.Reply(ctx, req.ID, map[string]any{"decision": decisionToWire(decision, paramsOf(req))})
}

// paramsOf returns the request params without copying when absent.
func paramsOf(req *jsonrpc2.Request) json.RawMessage {
	if req == nil || req.Params == nil {
		return nil
	}
	return *req.Params
}

// decisionToWire maps lipstick's decision onto Codex's own amendment mechanism.
//
// "allow_session" means "remember this", and Codex already carries the proposal
// (execpolicy pattern or network host rule) on the request. Using its fields is
// the whole point of composing rather than inventing a lipstick-side policy
// amendment that the engine would not understand.
func decisionToWire(d protocol.ApprovalDecision, params json.RawMessage) any {
	switch d {
	case protocol.DecisionAllow, protocol.DecisionAllowOnce:
		return "accept"
	case protocol.DecisionCancel:
		return "cancel"
	case protocol.DecisionAllowSession:
		var p struct {
			ExecPolicy []string        `json:"proposedExecpolicyAmendment"`
			Network    json.RawMessage `json:"proposedNetworkPolicyAmendment"`
		}
		if len(params) > 0 {
			_ = json.Unmarshal(params, &p)
		}
		if len(p.ExecPolicy) > 0 {
			return map[string]any{
				"acceptWithExecpolicyAmendment": map[string]any{
					"execpolicy_amendment": p.ExecPolicy,
				},
			}
		}
		if len(p.Network) > 0 && string(p.Network) != "null" {
			return map[string]any{
				"applyNetworkPolicyAmendment": map[string]any{
					"network_policy_amendment": json.RawMessage(p.Network),
				},
			}
		}
		return "acceptForSession"
	default:
		return "decline"
	}
}

// jsonIDString renders a request id as its plain string form. ID.String
// quotes string ids (it targets logging), so unquote first.
func jsonIDString(id jsonrpc2.ID) string {
	var s string
	if err := json.Unmarshal([]byte(id.String()), &s); err == nil {
		return s
	}
	return id.String()
}
