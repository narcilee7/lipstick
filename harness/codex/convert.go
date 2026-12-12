package codex

import (
	"encoding/json"

	"github.com/lipstick-dev/lipstick/protocol"
)

// convertNotification maps app-server notifications onto canonical events.
// turn/started and turn/completed are handled in the runtime (state capture
// and two-level end semantics); this covers the item lifecycle.
// Conservative by design: item types without a canonical mapping are
// skipped, refined against recorded transcripts before conformance.
func convertNotification(method string, params json.RawMessage) (protocol.Event, bool) {
	switch method {
	case "item/started":
		var p struct {
			Item struct {
				ID       string `json:"id"`
				ItemType string `json:"itemType"`
				Command  string `json:"command"`
			} `json:"item"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return protocol.Event{}, false
		}
		if p.Item.ItemType != "commandExecution" {
			return protocol.Event{}, false
		}
		return protocol.Event{
			Type: protocol.EventToolCall,
			Payload: protocol.ToolCallPayload{
				ToolCallID: p.Item.ID,
				Name:       "bash",
				Args:       json.RawMessage(`{"command":` + jsonString(p.Item.Command) + `}`),
				Status:     protocol.ToolCallStarted,
			},
			Raw: params,
		}, true
	case "item/agentMessage/delta":
		var p struct {
			Delta string `json:"delta"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return protocol.Event{}, false
		}
		return protocol.Event{
			Type:    protocol.EventTextDelta,
			Payload: protocol.TextDeltaPayload{Delta: p.Delta},
			Raw:     params,
		}, true
	case "item/commandExecution/outputDelta":
		var p struct {
			Delta string `json:"delta"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return protocol.Event{}, false
		}
		return protocol.Event{
			Type:    protocol.EventProgress,
			Payload: protocol.ProgressPayload{Message: p.Delta},
			Raw:     params,
		}, true
	case "item/completed":
		var p struct {
			Item struct {
				ID       string `json:"id"`
				ItemType string `json:"itemType"`
			} `json:"item"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return protocol.Event{}, false
		}
		if p.Item.ItemType != "commandExecution" {
			return protocol.Event{}, false
		}
		return protocol.Event{
			Type: protocol.EventToolCall,
			Payload: protocol.ToolCallPayload{
				ToolCallID: p.Item.ID,
				Name:       "bash",
				Status:     protocol.ToolCallCompleted,
			},
			Raw: params,
		}, true
	default:
		return protocol.Event{}, false
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
