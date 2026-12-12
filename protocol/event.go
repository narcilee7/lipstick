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
	Seq       *int64
	SessionID string
	RunID     string
	Type      EventType
	Payload   any
	Raw       json.RawMessage
}

type SystemInitPayload struct {
	Harness        string
	HarnessVersion string
	Model          string
	Capabilities   map[string]bool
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
	ToolCallID string
	Name       string
	Args       json.RawMessage
	Status     ToolCallStatus
	Result     string
	Error      string
}

type ApprovalKind string

const (
	ApprovalCommandExecution ApprovalKind = "command_execution"
	ApprovalFileChange       ApprovalKind = "file_change"
	ApprovalToolCall         ApprovalKind = "tool_call"
)

type ApprovalRequestPayload struct {
	ApprovalID string
	Kind       ApprovalKind
	Title      string
	Detail     json.RawMessage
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
	ApprovalID string
	Decision   ApprovalDecision
	Reason     string
}

type TurnCompletedPayload struct {
	StopReason string
}

type ErrorPayload struct {
	Message   string
	Retryable bool
}

type UsagePayload struct {
	InputTokens  int
	OutputTokens int
	CacheRead    int
	CacheWrite   int
	CostUSD      float64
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
)

type SessionStatePayload struct {
	Kind   SessionStateKind
	Detail string
}

type TextDeltaPayload struct {
	Delta string
}

// AuditPayload is one gateway audit record: channel traffic, edge decisions.
type AuditPayload struct {
	Kind      string // "inbound" | "outbound" | "authn" | "authz" | "pairing"
	Principal string
	Channel   string
	Surface   string
	Outcome   string // "ok" | "denied" | "queued" | "expired" | ...
	Detail    string
}
