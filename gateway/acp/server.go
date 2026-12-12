package acp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/sourcegraph/jsonrpc2"

	"github.com/lipstick-dev/lipstick/protocol"
)

// Host is the lipstick side of the ingress. The ACP server never touches the
// host's internals: it creates sessions, submits turns, subscribes to events and
// answers approvals. That keeps the protocol shim replaceable and testable
// without a harness.
type Host interface {
	// OpenSession creates a session from the ACP world description and
	// returns lipstick's session id.
	OpenSession(ctx context.Context, spec SessionSpec) (string, error)
	// Submit starts one turn and returns immediately.
	Submit(ctx context.Context, sessionID string, in protocol.Input) error
	// Cancel stops the current turn (ACP session/cancel).
	Cancel(ctx context.Context, sessionID string) error
	// Resolve answers an approval request.
	Resolve(ctx context.Context, sessionID, approvalID string, decision protocol.ApprovalDecision, reason string) error
	// Subscribe returns the session-wide event stream plus an unsubscribe.
	Subscribe() (<-chan protocol.Event, func())
	// ListSessions reports the sessions this host can serve, for session/list.
	ListSessions(ctx context.Context) ([]SessionInfo, error)
}

// SessionSpec is the subset of ACP's session/new that maps onto lipstick.
type SessionSpec struct {
	Cwd      string
	ExtraDir []string
	// SystemPrompt is the flattened instruction text, empty when the client
	// sent none.
	SystemPrompt string
	// MCPServers is passed through as raw JSON: the host decides how to
	// translate it into engine configuration.
	MCPServers json.RawMessage
}

// Server is the ACP ingress.
type Server struct {
	host Host
	info Implementation

	mu       sync.Mutex
	sessions map[string]*session
}

type session struct {
	id   string
	cwd  string
	mu   sync.Mutex
	stop string
}

// New builds the ingress.
func New(h Host, info Implementation) (*Server, error) {
	if h == nil {
		return nil, errors.New("acp: host is required")
	}
	if info.Name == "" {
		info.Name = "lipstick"
	}
	return &Server{host: h, info: info, sessions: make(map[string]*session)}, nil
}

// Serve runs the ingress over a stream until it closes. stdio is the transport
// every ACP client speaks.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.WriteCloser) error {
	conn := jsonrpc2.NewConn(ctx, jsonrpc2.NewPlainObjectStream(&readWriteCloser{r: r, w: w}), s)
	<-conn.DisconnectNotify()
	return nil
}

// Handle implements jsonrpc2.Handler.
//
// Long calls (session/prompt) reply asynchronously: the jsonrpc2 docs are
// explicit that a handler which waits blocks the whole connection, which would
// make every streamed update queue behind the prompt it belongs to.
func (s *Server) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	switch req.Method {
	case MethodInitialize:
		s.handleInitialize(ctx, conn, req)
	case MethodSessionNew:
		s.handleSessionNew(ctx, conn, req)
	case MethodSessionPrompt:
		go s.handleSessionPrompt(ctx, conn, req)
	case MethodSessionCancel:
		s.handleSessionCancel(ctx, conn, req)
	case MethodSessionList:
		s.handleSessionList(ctx, conn, req)
	case MethodSessionStatus:
		s.handleSessionStatus(ctx, conn, req)
	default:
		if !req.Notif {
			_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{
				Code:    jsonrpc2.CodeMethodNotFound,
				Message: "method not found: " + req.Method,
			})
		}
	}
}

func (s *Server) handleInitialize(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var in InitializeRequest
	if err := decodeParams(req, &in); err != nil {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	// We advertise exactly one version. A client that speaks a different one
	// sees ProtocolVersion in the response and disconnects itself, which is
	// the spec's contract: the agent answers with the version it supports.
	_ = conn.Reply(ctx, req.ID, InitializeResponse{
		ProtocolVersion: ProtocolVersion,
		AgentCapabilities: AgentCapabilities{
			// session/load is not wired yet (ADR-0011 gap A6); claiming it
			// would make editors offer "resume" and then fail.
			LoadSession: false,
			PromptCapabilities: PromptCapabilities{
				Image:           true,
				EmbeddedContext: true,
			},
		},
		AuthMethods: []json.RawMessage{},
		AgentInfo:   s.info,
	})
}

func (s *Server) handleSessionNew(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var in NewSessionRequest
	if err := decodeParams(req, &in); err != nil {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	if in.Cwd == "" {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInvalidParams, errors.New("cwd is required"))
		return
	}
	id, err := s.host.OpenSession(ctx, SessionSpec{
		Cwd:          in.Cwd,
		ExtraDir:     in.AdditionalDirectories,
		SystemPrompt: flattenSystemPrompt(in.SystemPrompt),
		MCPServers:   in.McpServers,
	})
	if err != nil {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInternalError, err)
		return
	}
	s.mu.Lock()
	s.sessions[id] = &session{id: id, cwd: in.Cwd}
	s.mu.Unlock()
	_ = conn.Reply(ctx, req.ID, NewSessionResponse{SessionID: id})
}

func (s *Server) handleSessionCancel(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var in CancelNotification
	if err := decodeParams(req, &in); err != nil {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	sess := s.session(in.SessionID)
	if sess == nil {
		return
	}
	sess.mu.Lock()
	sess.stop = StopCancelled
	sess.mu.Unlock()
	if err := s.host.Cancel(ctx, in.SessionID); err != nil && !errors.Is(err, context.Canceled) {
		// Cancellation is best-effort by nature; the turn still ends through
		// the event stream, which is what the client waits on.
		_ = err
	}
}

// handleSessionList implements session/list.
//
// A client filters by cwd; we filter here rather than trusting the client to,
// because a session's cwd is part of its identity.
func (s *Server) handleSessionList(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var in ListSessionsRequest
	if req.Params != nil {
		if err := decodeParams(req, &in); err != nil {
			s.replyError(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
			return
		}
	}
	all, err := s.host.ListSessions(ctx)
	if err != nil {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInternalError, err)
		return
	}
	out := ListSessionsResponse{Sessions: []SessionInfo{}}
	for _, info := range all {
		if in.Cwd != "" && info.Cwd != in.Cwd {
			continue
		}
		out.Sessions = append(out.Sessions, info)
	}
	_ = conn.Reply(ctx, req.ID, out)
}

// handleSessionStatus implements session/status.
//
// An unknown session is an error, not "saved": claiming a session exists when
// we cannot serve it would make a client resume into nothing.
func (s *Server) handleSessionStatus(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var in SessionStatusRequest
	if err := decodeParams(req, &in); err != nil {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	all, err := s.host.ListSessions(ctx)
	if err != nil {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInternalError, err)
		return
	}
	for _, info := range all {
		if info.SessionID == in.SessionID {
			_ = conn.Reply(ctx, req.ID, SessionStatusResponse{Status: SessionStatusOpen})
			return
		}
	}
	s.replyError(ctx, conn, req, jsonrpc2.CodeInvalidParams, fmt.Errorf("unknown session %q", in.SessionID))
}

// handleSessionPrompt relays one turn: it subscribes before submitting (events
// emitted between submit and subscribe would otherwise be lost), turns host
// events into ACP updates, and answers the prompt request when the turn ends.
func (s *Server) handleSessionPrompt(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var in PromptRequest
	if err := decodeParams(req, &in); err != nil {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	sess := s.session(in.SessionID)
	if sess == nil {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInvalidParams, fmt.Errorf("unknown session %q", in.SessionID))
		return
	}
	input, err := toInput(in.Prompt)
	if err != nil {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}

	events, unsubscribe := s.host.Subscribe()
	defer unsubscribe()

	sess.mu.Lock()
	sess.stop = ""
	sess.mu.Unlock()

	if err := s.host.Submit(ctx, in.SessionID, input); err != nil {
		s.replyError(ctx, conn, req, jsonrpc2.CodeInternalError, err)
		return
	}

	stop := s.relay(ctx, conn, sess, events)
	_ = conn.Reply(ctx, req.ID, PromptResponse{StopReason: stop})
}

// relay pumps host events for one session into ACP updates until the turn ends.
func (s *Server) relay(ctx context.Context, conn *jsonrpc2.Conn, sess *session, events <-chan protocol.Event) string {
	for {
		select {
		case <-ctx.Done():
			return StopCancelled
		case ev, ok := <-events:
			if !ok {
				return StopEndTurn
			}
			if ev.SessionID != "" && ev.SessionID != sess.id {
				continue // the bus is shared by every session
			}
			if stop, done := s.handleEvent(ctx, conn, sess, ev); done {
				return stop
			}
		}
	}
}

// handleEvent maps one canonical event onto ACP. done reports that the turn is
// over and carries the stop reason.
func (s *Server) handleEvent(ctx context.Context, conn *jsonrpc2.Conn, sess *session, ev protocol.Event) (string, bool) {
	switch ev.Type {
	case protocol.EventTextDelta:
		if p, ok := ev.Payload.(protocol.TextDeltaPayload); ok {
			s.notify(ctx, conn, sess.id, TextChunk(p.Delta))
		}
		return "", false
	case protocol.EventThoughtDelta:
		if p, ok := ev.Payload.(protocol.TextDeltaPayload); ok {
			s.notify(ctx, conn, sess.id, ThoughtChunk(p.Delta))
		}
		return "", false
	case protocol.EventToolCall:
		if p, ok := ev.Payload.(*protocol.ToolCallPayload); ok {
			s.notify(ctx, conn, sess.id, ToolCallUpdate(p.ToolCallID, p.Name, string(p.Status)))
		}
		return "", false
	case protocol.EventUsage:
		if p, ok := ev.Payload.(*protocol.UsagePayload); ok {
			s.notify(ctx, conn, sess.id, UsageUpdate(p.InputTokens, p.OutputTokens))
		}
		return "", false
	case protocol.EventApprovalRequest:
		if p, ok := ev.Payload.(*protocol.ApprovalRequestPayload); ok {
			// The reverse call blocks on the human, so it runs off the relay
			// loop; the turn continues when the decision arrives.
			go s.askPermission(ctx, conn, sess, *p)
		}
		return "", false
	case protocol.EventTurnCompleted:
		sess.mu.Lock()
		stop := sess.stop
		sess.mu.Unlock()
		if stop == "" {
			stop = StopEndTurn
		}
		return stop, true
	case protocol.EventError:
		return StopRefusal, true
	default:
		return "", false
	}
}

// askPermission performs the ACP reverse call and forwards the answer to the
// host. A client that cancels or errors rejects: never silently approve.
func (s *Server) askPermission(ctx context.Context, conn *jsonrpc2.Conn, sess *session, req protocol.ApprovalRequestPayload) {
	var resp PermissionResponse
	err := conn.Call(ctx, MethodRequestPermission, PermissionRequest{
		SessionID: sess.id,
		ToolCall: map[string]any{
			"toolCallId": req.ApprovalID,
			"title":      req.Title,
			"status":     "pending",
		},
		Options: StandardPermissionOptions(),
	}, &resp)

	decision := protocol.DecisionDeny
	reason := "permission request failed"
	if err == nil {
		decision, reason = decisionFor(resp.Outcome)
	}
	_ = s.host.Resolve(ctx, sess.id, req.ApprovalID, decision, reason)
}

// decisionFor maps an ACP outcome onto our decision enum.
//
// The narrowing matters: ACP's allow_always means "remember this choice", and
// remembering it globally would let an ACP client grant a scope nobody
// approved. It becomes a session-scoped allow.
func decisionFor(o PermissionOutcome) (protocol.ApprovalDecision, string) {
	if o.Outcome != PermissionOutcomeSelect {
		return protocol.DecisionCancel, "client canceled the permission request"
	}
	switch o.OptionID {
	case PermissionAllowOnce:
		return protocol.DecisionAllowOnce, "acp"
	case PermissionAllowAlways:
		return protocol.DecisionAllowSession, "acp: session-scoped"
	case PermissionRejectAlways, PermissionRejectOnce:
		return protocol.DecisionDeny, "acp"
	default:
		return protocol.DecisionDeny, "acp: unknown option " + o.OptionID
	}
}

func (s *Server) notify(ctx context.Context, conn *jsonrpc2.Conn, sessionID string, update any) {
	// Notification failures mean the client is gone; the turn will end through
	// the host's own cancellation.
	_ = conn.Notify(ctx, MethodSessionUpdate, SessionUpdateEnvelope{SessionID: sessionID, Update: update})
}

func (s *Server) session(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

func (s *Server) replyError(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request, code int64, err error) {
	if req.Notif {
		return
	}
	_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: code, Message: err.Error()})
}

// toInput converts ACP prompt content into our canonical input.
func toInput(blocks []ContentBlock) (protocol.Input, error) {
	var out []protocol.Block
	for _, b := range blocks {
		switch b.Type {
		case "text":
			out = append(out, protocol.Block{Type: protocol.BlockText, Text: b.Text})
		case "image":
			data, err := base64.StdEncoding.DecodeString(b.Data)
			if err != nil {
				return protocol.Input{}, fmt.Errorf("acp: image block: %w", err)
			}
			out = append(out, protocol.Block{Type: protocol.BlockImage, MIMEType: b.MimeType, Data: data})
		case "resource_link":
			out = append(out, protocol.Block{Type: protocol.BlockFileRef, Path: b.URI, Text: b.Name})
		default:
			// Refuse rather than silently drop: a prompt missing its content
			// produces a confident answer to a question nobody asked.
			return protocol.Input{}, fmt.Errorf("acp: unsupported prompt content %q", b.Type)
		}
	}
	if len(out) == 0 {
		return protocol.Input{}, errors.New("acp: prompt is empty")
	}
	return protocol.Input{Messages: []protocol.Message{{Role: "user", Content: out}}}, nil
}

// flattenSystemPrompt accepts both the string and structured forms.
func flattenSystemPrompt(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []ContentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var out string
		for _, b := range blocks {
			if b.Type == "text" {
				out += b.Text
			}
		}
		return out
	}
	return ""
}

func decodeParams(req *jsonrpc2.Request, v any) error {
	if req.Params == nil {
		return errors.New("missing params")
	}
	return json.Unmarshal(*req.Params, v)
}

// readWriteCloser adapts separate reader/writer streams (stdio, pipes) to the
// single stream jsonrpc2 wants.
type readWriteCloser struct {
	r io.Reader
	w io.WriteCloser
}

func (c *readWriteCloser) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *readWriteCloser) Write(p []byte) (int, error) { return c.w.Write(p) }
func (c *readWriteCloser) Close() error                { return c.w.Close() }
