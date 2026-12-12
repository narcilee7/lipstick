package protocol

import (
	"encoding/json"
	"fmt"
)

// Payload codec. Durable events are stored as JSON, so replay has to
// reconstruct the typed payload a consumer expects: a subscriber that asserts
// `ev.Payload.(ApprovalRequestPayload)` must keep working after a restart.
//
// The mapping lives here, next to the types, so adding an event type forces a
// decision about its payload instead of silently degrading to map[string]any.

// payloadRegistry maps a durable event type to a constructor for its payload.
var payloadRegistry = map[EventType]func() any{
	EventSystemInit:       func() any { return &SystemInitPayload{} },
	EventToolCall:         func() any { return &ToolCallPayload{} },
	EventApprovalRequest:  func() any { return &ApprovalRequestPayload{} },
	EventApprovalResolved: func() any { return &ApprovalResolvedPayload{} },
	EventTurnCompleted:    func() any { return &TurnCompletedPayload{} },
	EventError:            func() any { return &ErrorPayload{} },
	EventUsage:            func() any { return &UsagePayload{} },
	EventSessionState:     func() any { return &SessionStatePayload{} },
	EventAudit:            func() any { return &AuditPayload{} },
	EventAgentMessage:     func() any { return &AgentMessagePayload{} },
	EventContext:          func() any { return &ContextPayload{} },
	// Ephemeral events are never persisted; text deltas still need a type for
	// live subscribers that decode from the wire.
	EventTextDelta:    func() any { return &TextDeltaPayload{} },
	EventThoughtDelta: func() any { return &TextDeltaPayload{} },
}

// MarshalPayload encodes a payload. A nil payload encodes as JSON null.
func MarshalPayload(p any) (json.RawMessage, error) {
	if p == nil {
		return nil, nil
	}
	data, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("protocol: marshal payload: %w", err)
	}
	return data, nil
}

// UnmarshalPayload reconstructs a typed payload for an event type.
//
// Unknown event types (and ephemeral types without a payload shape) return the
// raw JSON rather than failing: a log written by a newer lipstick must still be
// readable by an older one, and dropping the record would lose audit history.
func UnmarshalPayload(t EventType, data json.RawMessage) (any, error) {
	if len(data) == 0 || string(data) == "null" {
		return nil, nil
	}
	newPayload, ok := payloadRegistry[t]
	if !ok {
		return data, nil
	}
	target := newPayload()
	if err := json.Unmarshal(data, target); err != nil {
		// A payload that no longer matches its type is a data problem, not a
		// reason to hide the event.
		return data, fmt.Errorf("protocol: unmarshal %s payload: %w", t, err)
	}
	return target, nil
}

// TypedPayload returns the payload of ev decoded into its canonical type. It is
// used on the replay path, where events arrive as JSON.
func (ev Event) TypedPayload() (any, error) {
	if ev.Payload != nil {
		return ev.Payload, nil
	}
	return UnmarshalPayload(ev.Type, ev.Raw)
}

// PayloadAs decodes an event payload into T. It accepts both shapes a consumer
// can see: the live one (the concrete struct or a pointer to it) and the
// replayed one (JSON in Raw, reconstructed by TypedPayload). Callers therefore
// never branch on whether an event came from a running driver or from the log.
func PayloadAs[T any](ev Event) (T, bool) {
	var out T

	p, err := ev.TypedPayload()
	if err != nil || p == nil {
		return out, false
	}
	if v, ok := p.(T); ok {
		return v, true
	}

	data, err := json.Marshal(p)
	if err != nil {
		return out, false
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, false
	}
	return out, true
}
