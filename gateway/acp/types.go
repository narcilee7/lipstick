// Package acp is the gateway's Agent Client Protocol ingress: it exposes
// lipstick sessions to ACP clients (editors, orchestrators) and, in the other
// direction, is the shape we use to delegate to external ACP agents
// (ADR-0011).
//
// Protocol framing and JSON-RPC 2.0 come from github.com/sourcegraph/jsonrpc2
// (ADR-0003); the ACP message shapes are mirrored here, not hand-rolled from
// memory: field names follow the v1 schema (camelCase), and the `sessionUpdate`
// discriminator carries snake_case values.
//
// This package owns the mapping, which is the only interesting part: ACP is a
// much finer-grained event model than ours, and every mapping decision is
// documented in ADR-0011.
package acp

import "encoding/json"

// ProtocolVersion is the ACP wire version this ingress speaks.
const ProtocolVersion = 1

// Method names, as they appear on the wire.
const (
	MethodInitialize        = "initialize"
	MethodSessionNew        = "session/new"
	MethodSessionPrompt     = "session/prompt"
	MethodSessionCancel     = "session/cancel"
	MethodSessionUpdate     = "session/update"
	MethodSessionList       = "session/list"
	MethodSessionStatus     = "session/status"
	MethodRequestPermission = "session/request_permission"
)

// Stop reasons a prompt turn can end with.
const (
	StopEndTurn        = "end_turn"
	StopMaxTokens      = "max_tokens"
	StopMaxTurnRequest = "max_turn_requests"
	StopRefusal        = "refusal"
	StopCancelled      = "cancelled" //nolint:misspell // ACP v1 wire value is British-spelled
)

// Permission option kinds, per the v1 schema.
const (
	PermissionAllowOnce     = "allow_once"
	PermissionAllowAlways   = "allow_always"
	PermissionRejectOnce    = "reject_once"
	PermissionRejectAlways  = "reject_always"
	PermissionOutcomeCancel = "cancelled" //nolint:misspell // ACP v1 wire value is British-spelled
	PermissionOutcomeSelect = "selected"
)

// Implementation identifies this side of the connection.
type Implementation struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// InitializeRequest is the client's opening call.
type InitializeRequest struct {
	ProtocolVersion    int             `json:"protocolVersion"`
	ClientCapabilities json.RawMessage `json:"clientCapabilities,omitempty"`
	ClientInfo         *Implementation `json:"clientInfo,omitempty"`
}

// InitializeResponse reports what this ingress can do.
//
// Capabilities here describe ACP-level features, not harness capabilities: ACP
// clients gate optional messages on these flags, so an over-declaration makes a
// client send updates we cannot honor.
type InitializeResponse struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
	AuthMethods       []json.RawMessage `json:"authMethods"`
	AgentInfo         Implementation    `json:"agentInfo"`
}

// AgentCapabilities mirrors the v1 fields we actually implement.
type AgentCapabilities struct {
	// LoadSession: we can resume a session by id. Off until session/load is
	// wired (ADR-0011 gap A6).
	LoadSession bool `json:"loadSession,omitempty"`
	// PromptCapabilities describes content this ingress accepts in prompts.
	PromptCapabilities PromptCapabilities `json:"promptCapabilities,omitempty"`
}

// PromptCapabilities declares accepted prompt content.
type PromptCapabilities struct {
	Image           bool `json:"image,omitempty"`
	Audio           bool `json:"audio,omitempty"`
	EmbeddedContext bool `json:"embeddedContext,omitempty"`
}

// NewSessionRequest carries the agent's world: where it runs, what tools it
// gets, and what instructions it follows. These map onto our SessionSpec, which
// is why the binder's projection survives the trip.
type NewSessionRequest struct {
	Cwd string `json:"cwd"`
	// AdditionalDirectories and McpServers are required by the v1 schema:
	// omitting them makes a strict agent reject the call with "invalid
	// params" (measured against claude-agent-acp). Empty arrays are the
	// correct "none" value, and nil is normalized before sending.
	AdditionalDirectories []string        `json:"additionalDirectories"`
	McpServers            json.RawMessage `json:"mcpServers"`
	SystemPrompt          json.RawMessage `json:"systemPrompt,omitempty"`
}

// NewSessionResponse returns the session id used by every later call.
type NewSessionResponse struct {
	SessionID string `json:"sessionId"`
}

// PromptRequest is one user turn.
type PromptRequest struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

// PromptResponse ends the turn.
type PromptResponse struct {
	StopReason string `json:"stopReason"`
}

// ContentBlock is a tagged content item. Only the fields this ingress
// understands are declared; unknown fields are preserved by the caller's raw
// message when needed.
type ContentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"` // base64 payload for images/audio
	URI      string `json:"uri,omitempty"`
	Name     string `json:"name,omitempty"`
}

// SessionUpdateEnvelope is the notification payload: a session id plus one
// update, discriminated by "sessionUpdate".
type SessionUpdateEnvelope struct {
	SessionID string `json:"sessionId"`
	Update    any    `json:"update"`
}

// CancelNotification asks to stop the current turn.
type CancelNotification struct {
	SessionID string `json:"sessionId"`
}

// TextChunk builds an `agent_message_chunk` update.
func TextChunk(text string) map[string]any {
	return map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": text},
	}
}

// ThoughtChunk builds an `agent_thought_chunk` update.
func ThoughtChunk(text string) map[string]any {
	return map[string]any{
		"sessionUpdate": "agent_thought_chunk",
		"content":       map[string]any{"type": "text", "text": text},
	}
}

// ToolCallUpdate builds a tool call status update.
//
// ACP splits "new tool call" (ToolCall) from "status/result update"
// (ToolCallUpdate) while we keep one upserted record per tool_call_id; both ACP
// forms are emitted from our single event.
func ToolCallUpdate(toolCallID, title, status string) map[string]any {
	return map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    toolCallID,
		"title":         title,
		"status":        status,
	}
}

// UsageUpdate builds a context/cost update.
func UsageUpdate(inputTokens, outputTokens int) map[string]any {
	return map[string]any{
		"sessionUpdate": "usage_update",
		"usage": map[string]any{
			"inputTokens":  inputTokens,
			"outputTokens": outputTokens,
		},
	}
}

// PermissionOption is one choice offered to the client.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// PermissionRequest is the reverse call: the agent asks the client to approve.
type PermissionRequest struct {
	SessionID string             `json:"sessionId"`
	ToolCall  any                `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

// PermissionResponse carries the client's choice.
type PermissionResponse struct {
	Outcome PermissionOutcome `json:"outcome"`
}

// PermissionOutcome is either a selected option or a cancellation.
type PermissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

// StandardPermissionOptions is the option set we offer for an approval.
func StandardPermissionOptions() []PermissionOption {
	return []PermissionOption{
		{OptionID: PermissionAllowOnce, Name: "Allow once", Kind: PermissionAllowOnce},
		{OptionID: PermissionAllowAlways, Name: "Allow for this session", Kind: PermissionAllowAlways},
		{OptionID: PermissionRejectOnce, Name: "Reject", Kind: PermissionRejectOnce},
		{OptionID: PermissionRejectAlways, Name: "Reject always", Kind: PermissionRejectAlways},
	}
}

// ListSessionsRequest is session/list. A cursor is opaque to the client.
type ListSessionsRequest struct {
	Cwd    string `json:"cwd,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// SessionInfo is one row of session/list.
type SessionInfo struct {
	SessionID             string   `json:"sessionId"`
	Cwd                   string   `json:"cwd"`
	AdditionalDirectories []string `json:"additionalDirectories,omitempty"`
	Title                 string   `json:"title,omitempty"`
}

// ListSessionsResponse answers session/list.
type ListSessionsResponse struct {
	Sessions   []SessionInfo `json:"sessions"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

// SessionStatusRequest is session/status.
type SessionStatusRequest struct {
	SessionID string `json:"sessionId"`
}

// SessionStatusResponse answers session/status.
//
// The status vocabulary is ACP's unstable session_status feature: a string,
// currently "open" or "saved". We only ever report "open", because "in memory"
// is exactly what our registry means.
type SessionStatusResponse struct {
	Status string `json:"status"`
}

// Session status values.
const (
	SessionStatusOpen  = "open"
	SessionStatusSaved = "saved"
)
