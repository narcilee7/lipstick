package pi

import (
	"encoding/json"

	"github.com/lipstick-dev/lipstick/protocol"
)

// convertEvent maps a Pi RPC session event onto the canonical event model.
// The mappings below cover the documented core (message_update text deltas,
// agent_end, agent_settled); the rest of Pi's event taxonomy is refined
// against recorded transcripts before conformance.
func convertEvent(raw json.RawMessage) (protocol.Event, bool) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return protocol.Event{}, false
	}
	switch head.Type {
	case "message_update":
		var rec struct {
			AssistantMessageEvent struct {
				Type  string `json:"type"`
				Delta string `json:"delta"`
			} `json:"assistantMessageEvent"`
		}
		if err := json.Unmarshal(raw, &rec); err != nil {
			return protocol.Event{}, false
		}
		if rec.AssistantMessageEvent.Type == "text_delta" {
			return protocol.Event{
				Type:    protocol.EventTextDelta,
				Payload: protocol.TextDeltaPayload{Delta: rec.AssistantMessageEvent.Delta},
				Raw:     raw,
			}, true
		}
		return protocol.Event{}, false
	case "agent_end":
		return protocol.Event{
			Type:    protocol.EventTurnCompleted,
			Payload: protocol.TurnCompletedPayload{StopReason: "stop"},
			Raw:     raw,
		}, true
	case "agent_settled":
		return protocol.Event{
			Type:    protocol.EventSessionState,
			Payload: protocol.SessionStatePayload{Kind: protocol.SessionSettled},
			Raw:     raw,
		}, true
	default:
		return protocol.Event{}, false
	}
}
