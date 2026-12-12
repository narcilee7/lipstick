package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/sourcegraph/jsonrpc2"
)

// Client drives an external ACP agent (ADR-0011, role B: delegation downward).
//
// The interesting part is what we implement rather than call: an ACP agent asks
// its client to read files and run commands. Those requests are answered here by
// the ports below, which is how an external agent ends up executing inside
// lipstick's Environment and Sandbox instead of straight on the host.
type Client struct {
	// Files serves fs/read_text_file and fs/write_text_file.
	Files FileSystem
	// Terminals serves terminal/create|output|wait_for_exit|kill|release.
	Terminals Terminals
	// Permission answers session/request_permission. Nil auto-rejects: an
	// external agent must never be approved by silence.
	Permission PermissionApprover
	// OnUpdate receives every session/update. Nil drops them.
	OnUpdate func(SessionUpdateEnvelope)

	conn *jsonrpc2.Conn

	mu       sync.Mutex
	sessions map[string]bool
}

// FileSystem is the confinement boundary for agent-requested file access.
//
// Implementations must reject paths outside the session's roots — an ACP agent
// asking for /etc/passwd is exactly the case this exists for.
type FileSystem interface {
	ReadTextFile(ctx context.Context, req ReadFileRequest) (string, error)
	WriteTextFile(ctx context.Context, req WriteFileRequest) error
}

// Terminals runs commands on behalf of an external agent. Implementations are
// expected to route through lipstick's sandbox, so an agent's shell command is
// subject to the same policy as our own harness's.
type Terminals interface {
	Create(ctx context.Context, req TerminalCreateRequest) (string, error)
	Output(ctx context.Context, sessionID, terminalID string) (TerminalOutput, error)
	WaitForExit(ctx context.Context, sessionID, terminalID string) (TerminalExit, error)
	Kill(ctx context.Context, sessionID, terminalID string) error
	Release(ctx context.Context, sessionID, terminalID string) error
}

// PermissionApprover decides an external agent's permission request through
// lipstick's own policy, so the decision is ours and it is auditable.
type PermissionApprover interface {
	Approve(ctx context.Context, req PermissionRequest) PermissionResponse
}

// PermissionApproverFunc adapts a function.
type PermissionApproverFunc func(ctx context.Context, req PermissionRequest) PermissionResponse

// Approve implements PermissionApprover.
func (f PermissionApproverFunc) Approve(ctx context.Context, req PermissionRequest) PermissionResponse {
	return f(ctx, req)
}

// --- wire types (client-facing side of ACP) ---

// ReadFileRequest is fs/read_text_file.
type ReadFileRequest struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Line      *int   `json:"line,omitempty"`
	Limit     *int   `json:"limit,omitempty"`
}

// WriteFileRequest is fs/write_text_file.
type WriteFileRequest struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Content   string `json:"content"`
}

// EnvVariable is one environment entry in a terminal request.
type EnvVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// TerminalCreateRequest is terminal/create.
type TerminalCreateRequest struct {
	SessionID       string        `json:"sessionId"`
	Command         string        `json:"command"`
	Args            []string      `json:"args,omitempty"`
	Env             []EnvVariable `json:"env,omitempty"`
	Cwd             string        `json:"cwd,omitempty"`
	OutputByteLimit *int64        `json:"outputByteLimit,omitempty"`
}

// TerminalExit is the exit status of a terminal.
type TerminalExit struct {
	ExitCode *int   `json:"exitCode,omitempty"`
	Signal   string `json:"signal,omitempty"`
}

// TerminalOutput is terminal/output's response.
type TerminalOutput struct {
	Output     string        `json:"output"`
	Truncated  bool          `json:"truncated"`
	ExitStatus *TerminalExit `json:"exitStatus,omitempty"`
}

// --- construction ---

// Dial connects to an external ACP agent over an already-started process'
// stdin/stdout, then performs initialize and reports the agent's info.
func Dial(ctx context.Context, r io.Reader, w io.WriteCloser, info Implementation) (*Client, error) {
	c := &Client{sessions: make(map[string]bool)}
	conn := jsonrpc2.NewConn(ctx, jsonrpc2.NewPlainObjectStream(&readWriteCloser{r: r, w: w}), c)
	c.conn = conn

	var res InitializeResponse
	if err := conn.Call(ctx, MethodInitialize, InitializeRequest{
		ProtocolVersion: ProtocolVersion,
		ClientInfo:      &info,
	}, &res); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("acp: initialize: %w", err)
	}
	if res.ProtocolVersion != ProtocolVersion {
		// A different wire version means the message shapes we just agreed on
		// may not be ours; refusing is better than a silent mismatch.
		_ = conn.Close()
		return nil, fmt.Errorf("acp: agent speaks protocol %d, we speak %d", res.ProtocolVersion, ProtocolVersion)
	}
	return c, nil
}

// Handle implements jsonrpc2.Handler: it answers the agent's reverse calls.
func (c *Client) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Notif {
		if req.Method == MethodSessionUpdate {
			c.handleUpdate(req)
		}
		return
	}
	switch req.Method {
	case MethodRequestPermission:
		c.handlePermission(ctx, conn, req)
	case "fs/read_text_file":
		c.handleRead(ctx, conn, req)
	case "fs/write_text_file":
		c.handleWrite(ctx, conn, req)
	case "terminal/create":
		c.handleTerminalCreate(ctx, conn, req)
	case "terminal/output":
		c.handleTerminalOutput(ctx, conn, req)
	case "terminal/wait_for_exit":
		c.handleTerminalWait(ctx, conn, req)
	case "terminal/kill":
		c.handleTerminalKill(ctx, conn, req)
	case "terminal/release":
		c.handleTerminalRelease(ctx, conn, req)
	default:
		_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{
			Code:    jsonrpc2.CodeMethodNotFound,
			Message: "method not found: " + req.Method,
		})
	}
}

func (c *Client) handleUpdate(req *jsonrpc2.Request) {
	if c.OnUpdate == nil {
		return
	}
	var env SessionUpdateEnvelope
	if err := decodeParams(req, &env); err != nil {
		return
	}
	c.OnUpdate(env)
}

// handlePermission routes the decision through our policy. With no approver the
// answer is a rejection, never an implicit allow.
func (c *Client) handlePermission(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var in PermissionRequest
	if err := decodeParams(req, &in); err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	if c.Permission == nil {
		_ = conn.Reply(ctx, req.ID, PermissionResponse{
			Outcome: PermissionOutcome{Outcome: PermissionOutcomeCancel},
		})
		return
	}
	_ = conn.Reply(ctx, req.ID, c.Permission.Approve(ctx, in))
}

func (c *Client) handleRead(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if c.Files == nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeMethodNotFound, errors.New("filesystem not offered"))
		return
	}
	var in ReadFileRequest
	if err := decodeParams(req, &in); err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	content, err := c.Files.ReadTextFile(ctx, in)
	if err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInternalError, err)
		return
	}
	_ = conn.Reply(ctx, req.ID, map[string]any{"content": content})
}

func (c *Client) handleWrite(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if c.Files == nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeMethodNotFound, errors.New("filesystem not offered"))
		return
	}
	var in WriteFileRequest
	if err := decodeParams(req, &in); err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	if err := c.Files.WriteTextFile(ctx, in); err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInternalError, err)
		return
	}
	_ = conn.Reply(ctx, req.ID, map[string]any{})
}

func (c *Client) handleTerminalCreate(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if c.Terminals == nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeMethodNotFound, errors.New("terminal not offered"))
		return
	}
	var in TerminalCreateRequest
	if err := decodeParams(req, &in); err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	id, err := c.Terminals.Create(ctx, in)
	if err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInternalError, err)
		return
	}
	_ = conn.Reply(ctx, req.ID, map[string]any{"terminalId": id})
}

func (c *Client) handleTerminalOutput(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var in struct {
		SessionID  string `json:"sessionId"`
		TerminalID string `json:"terminalId"`
	}
	if err := decodeParams(req, &in); err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	out, err := c.Terminals.Output(ctx, in.SessionID, in.TerminalID)
	if err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInternalError, err)
		return
	}
	_ = conn.Reply(ctx, req.ID, out)
}

func (c *Client) handleTerminalWait(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var in struct {
		SessionID  string `json:"sessionId"`
		TerminalID string `json:"terminalId"`
	}
	if err := decodeParams(req, &in); err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	exit, err := c.Terminals.WaitForExit(ctx, in.SessionID, in.TerminalID)
	if err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInternalError, err)
		return
	}
	_ = conn.Reply(ctx, req.ID, exit)
}

func (c *Client) handleTerminalKill(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var in struct {
		SessionID  string `json:"sessionId"`
		TerminalID string `json:"terminalId"`
	}
	if err := decodeParams(req, &in); err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	if err := c.Terminals.Kill(ctx, in.SessionID, in.TerminalID); err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInternalError, err)
		return
	}
	_ = conn.Reply(ctx, req.ID, map[string]any{})
}

func (c *Client) handleTerminalRelease(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var in struct {
		SessionID  string `json:"sessionId"`
		TerminalID string `json:"terminalId"`
	}
	if err := decodeParams(req, &in); err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInvalidParams, err)
		return
	}
	if err := c.Terminals.Release(ctx, in.SessionID, in.TerminalID); err != nil {
		c.replyErr(ctx, conn, req, jsonrpc2.CodeInternalError, err)
		return
	}
	_ = conn.Reply(ctx, req.ID, map[string]any{})
}

func (c *Client) replyErr(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request, code int64, err error) {
	_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: code, Message: err.Error()})
}

// NewSession asks the external agent for a session and records it.
func (c *Client) NewSession(ctx context.Context, req NewSessionRequest) (string, error) {
	// The schema requires both arrays; a strict agent rejects the request
	// outright when they are absent, so normalize instead of relying on the
	// peer's tolerance.
	if req.AdditionalDirectories == nil {
		req.AdditionalDirectories = []string{}
	}
	if len(req.McpServers) == 0 {
		req.McpServers = json.RawMessage(`[]`)
	}
	var res NewSessionResponse
	if err := c.conn.Call(ctx, MethodSessionNew, req, &res); err != nil {
		return "", fmt.Errorf("acp: session/new: %w", err)
	}
	c.mu.Lock()
	c.sessions[res.SessionID] = true
	c.mu.Unlock()
	return res.SessionID, nil
}

// Prompt runs one turn on the external agent and returns its stop reason. The
// updates arrive through OnUpdate while this call is in flight.
func (c *Client) Prompt(ctx context.Context, sessionID string, blocks []ContentBlock) (string, error) {
	var res PromptResponse
	if err := c.conn.Call(ctx, MethodSessionPrompt, PromptRequest{SessionID: sessionID, Prompt: blocks}, &res); err != nil {
		return "", fmt.Errorf("acp: session/prompt: %w", err)
	}
	return res.StopReason, nil
}

// Cancel asks the external agent to stop the current turn.
func (c *Client) Cancel(ctx context.Context, sessionID string) error {
	return c.conn.Notify(ctx, MethodSessionCancel, CancelNotification{SessionID: sessionID})
}

// Close drops the connection.
func (c *Client) Close() error { return c.conn.Close() }

// TextPrompt is a one-block convenience.
func TextPrompt(text string) []ContentBlock {
	return []ContentBlock{{Type: "text", Text: text}}
}

var _ jsonrpc2.Handler = (*Client)(nil)

// ensure imports used by tests stay honest
var _ = json.Marshal
