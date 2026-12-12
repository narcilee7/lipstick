package claude

import (
	"encoding/json"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/protocol"
)

// convertMessage maps one stream-json SDK message onto canonical events.
// Partial token deltas are not mapped (the CLI sends whole blocks unless
// --include-partial-messages is set); conservative, refined against
// recorded transcripts before conformance.
func convertMessage(raw json.RawMessage, captureSessionID func(string), version string, caps harness.CapabilitySet) []protocol.Event {
	var head struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil
	}
	switch head.Type {
	case "system":
		if head.Subtype != "init" {
			return nil
		}
		var msg struct {
			SessionID string `json:"session_id"`
			Model     string `json:"model"`
		}
		_ = json.Unmarshal(raw, &msg)
		captureSessionID(msg.SessionID)
		return []protocol.Event{{
			Type: protocol.EventSystemInit,
			// Pointer payload: replayed events decode into pointers, so a
			// live value type would make subscribers miss one of the two.
			Payload: &protocol.SystemInitPayload{
				Harness:        "claude-code",
				HarnessVersion: version,
				Model:          msg.Model,
				Capabilities:   caps.Map(),
			},
			Raw: raw,
		}}
	case "assistant":
		var msg struct {
			Message struct {
				Content []struct {
					Type  string          `json:"type"`
					Text  string          `json:"text"`
					ID    string          `json:"id"`
					Name  string          `json:"name"`
					Input json.RawMessage `json:"input"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil
		}
		var out []protocol.Event
		for _, b := range msg.Message.Content {
			switch b.Type {
			case "text":
				out = append(out, protocol.Event{
					Type:    protocol.EventTextDelta,
					Payload: protocol.TextDeltaPayload{Delta: b.Text},
					Raw:     raw,
				})
			case "tool_use":
				out = append(out, protocol.Event{
					Type: protocol.EventToolCall,
					Payload: protocol.ToolCallPayload{
						ToolCallID: b.ID,
						Name:       b.Name,
						Args:       b.Input,
						Status:     protocol.ToolCallStarted,
					},
					Raw: raw,
				})
			}
		}
		return out
	case "user":
		// Tool results ride user-role messages in the SDK protocol.
		var msg struct {
			Message struct {
				Content []struct {
					Type      string `json:"type"`
					ToolUseID string `json:"tool_use_id"`
					Content   any    `json:"content"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil
		}
		var out []protocol.Event
		for _, b := range msg.Message.Content {
			if b.Type != "tool_result" {
				continue
			}
			result, _ := json.Marshal(b.Content)
			out = append(out, protocol.Event{
				Type: protocol.EventToolCall,
				Payload: protocol.ToolCallPayload{
					ToolCallID: b.ToolUseID,
					Status:     protocol.ToolCallCompleted,
					Result:     string(result),
				},
				Raw: raw,
			})
		}
		return out
	case "result":
		var msg struct {
			SessionID string `json:"session_id"`
			Subtype   string `json:"subtype"`
			Usage     struct {
				InputTokens              int `json:"input_tokens"`
				OutputTokens             int `json:"output_tokens"`
				CacheReadInputTokens     int `json:"cache_read_input_tokens"`
				CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			} `json:"usage"`
			TotalCostUSD float64 `json:"total_cost_usd"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil
		}
		captureSessionID(msg.SessionID)
		stop := "stop"
		if msg.Subtype == "error" {
			stop = "error"
		}
		return []protocol.Event{
			{
				Type: protocol.EventUsage,
				Payload: protocol.UsagePayload{
					InputTokens:  msg.Usage.InputTokens,
					OutputTokens: msg.Usage.OutputTokens,
					CacheRead:    msg.Usage.CacheReadInputTokens,
					CacheWrite:   msg.Usage.CacheCreationInputTokens,
					CostUSD:      msg.TotalCostUSD,
				},
				Raw: raw,
			},
			{
				Type:    protocol.EventTurnCompleted,
				Payload: protocol.TurnCompletedPayload{StopReason: stop},
				Raw:     raw,
			},
		}
	default:
		return nil
	}
}
