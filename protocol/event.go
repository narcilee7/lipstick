package protocol

import "encoding/json"

// EventType classifies events on the wire. Durable events are persisted to the
// session event log and replayable; ephemeral events are streaming-only.
type EventType string

const (
	EventSystemInit       EventType = "system_init"
	EventToolCall         EventType = "tool_call"
	EventApprovalRequest  EventType = "approval_request"
	EventApprovalResolved EventType = "approval_resolved"
	EventTurnCompleted    EventType = "turn_completed"
	EventError            EventType = "error"
	EventUsage            EventType = "usage"
	EventSessionState     EventType = "session_state"
	// EventAudit records gateway traffic and edge decisions. It is durable:
	// "all inbound and outbound I/O is recorded in the event log".
	EventAudit EventType = "audit"
	// EventAgentMessage is the turn's final assistant text, durable.
	//
	// Streaming deltas are ephemeral by design (droppable, never persisted), so
	// without this event a replayed session would show that a turn happened
	// but not what was said. The host assembles the deltas and emits one
	// message when the turn ends.
	EventAgentMessage EventType = "agent_message"

	// EventContext records what was assembled for one turn: which sources
	// contributed, how many bytes, and what the budget dropped. It is
	// durable because "the agent did not know" must stay diagnosable after
	// the fact; the assembled text itself is not stored.
	EventContext EventType = "context"

	EventTextDelta    EventType = "text_delta"
	EventThoughtDelta EventType = "thought_delta"
	EventProgress     EventType = "progress"
)

func (t EventType) Durable() bool {
	switch t {
	case EventTextDelta, EventThoughtDelta, EventProgress:
		return false
	default:
		return true
	}
}

// Event is the canonical envelope. Seq is nil for ephemeral events; for durable
// events it is assigned by the EventLog on Append, monotonic per session, gaps
// allowed. Raw carries the harness-native payload for pass-through consumers.
type Event struct {
	Seq       *int64 `json:"seq,omitempty"`
	SessionID string `json:"session_id"`
	RunID     string `json:"run_id,omitempty"`
	// TurnID identifies one user turn. It is assigned by the host when the
	// input is accepted, so every event produced while answering that input
	// (including queued/steered runs) shares it.
	TurnID string `json:"turn_id,omitempty"`
	// Step is monotonic within a turn and counts durable events (1-based).
	// Ephemeral events carry the step they belong to; they do not advance it,
	// so a text delta can be placed relative to the structural events around
	// it without exploding the counter.
	Step int `json:"step,omitempty"`
	// CausedBy is the domain id of the object that produced this event
	// (tool_call_id, approval_id, item id). It is not a graph edge to an event
	// sequence number: engines name their own objects, and those names are what
	// the audit trail can be traced back through.
	CausedBy string          `json:"caused_by,omitempty"`
	Type     EventType       `json:"type"`
	Payload  any             `json:"payload,omitempty"`
	Raw      json.RawMessage `json:"raw,omitempty"`
}

type SystemInitPayload struct {
	Harness        string          `json:"harness"`
	HarnessVersion string          `json:"harness_version"`
	Model          string          `json:"model"`
	Capabilities   map[string]bool `json:"capabilities,omitempty"`
}

type ToolCallStatus string

const (
	ToolCallStarted   ToolCallStatus = "started"
	ToolCallRunning   ToolCallStatus = "running"
	ToolCallCompleted ToolCallStatus = "completed"
	ToolCallFailed    ToolCallStatus = "failed"
)

// ToolCallPayload is upserted by ToolCallID as the call progresses
// (started -> running -> completed/failed).
type ToolCallPayload struct {
	ToolCallID string          `json:"tool_call_id"`
	Name       string          `json:"name"`
	Args       json.RawMessage `json:"args,omitempty"`
	Status     ToolCallStatus  `json:"status"`
	Result     string          `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
}

type ApprovalKind string

const (
	ApprovalCommandExecution ApprovalKind = "command_execution"
	ApprovalFileChange       ApprovalKind = "file_change"
	ApprovalToolCall         ApprovalKind = "tool_call"
)

type ApprovalRequestPayload struct {
	ApprovalID string          `json:"approval_id"`
	Kind       ApprovalKind    `json:"kind"`
	Title      string          `json:"title"`
	Detail     json.RawMessage `json:"detail,omitempty"`
}

type ApprovalDecision string

const (
	DecisionAllow        ApprovalDecision = "allow"
	DecisionAllowOnce    ApprovalDecision = "allow_once"
	DecisionAllowSession ApprovalDecision = "allow_session"
	DecisionDeny         ApprovalDecision = "deny"
	DecisionCancel       ApprovalDecision = "cancel"
)

type ApprovalResolvedPayload struct {
	ApprovalID string           `json:"approval_id"`
	Decision   ApprovalDecision `json:"decision"`
	Reason     string           `json:"reason,omitempty"`
}

type TurnCompletedPayload struct {
	StopReason string `json:"stop_reason"`
}

type ErrorPayload struct {
	Message   string `json:"message"`
	Retryable bool   `json:"retryable,omitempty"`
}

type UsagePayload struct {
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CacheRead    int     `json:"cache_read,omitempty"`
	CacheWrite   int     `json:"cache_write,omitempty"`
	CostUSD      float64 `json:"cost_usd,omitempty"`
}

// ProgressPayload is a heartbeat from long-running activity (command
// output streams, tool progress).
type ProgressPayload struct {
	Message string
}

type SessionStateKind string

const (
	SessionBound   SessionStateKind = "bound"
	SessionRebound SessionStateKind = "rebound"
	SessionSettled SessionStateKind = "settled"
	// SessionAborted records that a turn was stopped on purpose (Ctrl-C,
	// SIGTERM) rather than finishing or failing. Without it a killed turn is
	// indistinguishable from a turn that is still running, which is exactly the
	// question an operator has after one.
	SessionAborted SessionStateKind = "aborted"
)

type SessionStatePayload struct {
	Kind   SessionStateKind `json:"kind"`
	Detail string           `json:"detail,omitempty"`
}

type TextDeltaPayload struct {
	Delta string `json:"delta"`
}

// AgentMessagePayload is the assembled assistant text of one turn.
type AgentMessagePayload struct {
	Text string `json:"text"`
}

// ContextPayload is the auditable accounting of one turn's assembled
// world-state (see assembly.Result).
type ContextPayload struct {
	Bytes int `json:"bytes"`
	// BudgetBytes is the ceiling the assembler had for this turn. Bytes +
	// dropped sources explain how the world was cut down.
	BudgetBytes int `json:"budget_bytes,omitempty"`
	// InputTokens is the last prompt size the engine reported (usage event).
	// It is observation, not a budget: lipstick never tokenizes.
	InputTokens int      `json:"input_tokens,omitempty"`
	Sources     []string `json:"sources,omitempty"`
	Dropped     []string `json:"dropped,omitempty"`
	Truncated   bool     `json:"truncated,omitempty"`
	Errors      []string `json:"errors,omitempty"`
}

// AuditPayload is one gateway audit record: channel traffic, edge decisions.
type AuditPayload struct {
	Kind      string `json:"kind"` // "inbound" | "outbound" | "authn" | "authz" | "pairing"
	Principal string `json:"principal,omitempty"`
	Channel   string `json:"channel,omitempty"`
	Surface   string `json:"surface,omitempty"`
	Outcome   string `json:"outcome,omitempty"` // "ok" | "denied" | "queued" | "expired" | ...
	Detail    string `json:"detail,omitempty"`
}
