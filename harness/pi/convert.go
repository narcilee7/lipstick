package pi

import (
	"encoding/json"
	"strings"

	"github.com/lipstick-dev/lipstick/protocol"
)

// convertEvent maps a Pi RPC session event onto the canonical event model.
//
// The mapping is taken from Pi's own event reference (docs/json.md), not from
// guessing at field names, and every frame used here appears in a recorded run.
// What is mapped and why:
//
//	message_update (text_delta)      → text_delta      ephemeral, live only
//	message_update (thinking_delta)  → thought_delta    ephemeral, live only
//	message_end (assistant + usage)  → usage            durable; the budget
//	                                                    brake reads these, so a
//	                                                    driver that drops them
//	                                                    silently disables it
//	tool_execution_start             → tool_call        durable, status started
//	tool_execution_end               → tool_call        durable, completed/failed
//	agent_end                        → turn_completed
//	agent_settled                    → session_state (settled)
//
// Deliberately unmapped: tool_execution_update (partial output is a progress
// signal, and progress is ephemeral by contract — mapping it to a durable
// tool_call would rewrite the same record many times per second).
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
		switch rec.AssistantMessageEvent.Type {
		case "text_delta":
			return protocol.Event{
				Type:    protocol.EventTextDelta,
				Payload: protocol.TextDeltaPayload{Delta: rec.AssistantMessageEvent.Delta},
				Raw:     raw,
			}, true
		case "thinking_delta":
			return protocol.Event{
				Type:    protocol.EventThoughtDelta,
				Payload: protocol.TextDeltaPayload{Delta: rec.AssistantMessageEvent.Delta},
				Raw:     raw,
			}, true
		}
		return protocol.Event{}, false

	case "message_end":
		// Only assistant messages carry provider usage; user/tool/system
		// messages repeat the same frame shape without it.
		var rec struct {
			Message struct {
				Role  string          `json:"role"`
				Usage *piUsage        `json:"usage"`
				Stop  json.RawMessage `json:"stopReason"`
			} `json:"message"`
		}
		if err := json.Unmarshal(raw, &rec); err != nil {
			return protocol.Event{}, false
		}
		if rec.Message.Role != "assistant" || rec.Message.Usage == nil || !rec.Message.Usage.reported() {
			return protocol.Event{}, false
		}
		return protocol.Event{
			Type:    protocol.EventUsage,
			Payload: rec.Message.Usage.payload(),
			Raw:     raw,
		}, true

	case "tool_execution_start":
		var rec piToolEvent
		if err := json.Unmarshal(raw, &rec); err != nil {
			return protocol.Event{}, false
		}
		return protocol.Event{
			Type:     protocol.EventToolCall,
			CausedBy: rec.ToolCallID,
			Payload: protocol.ToolCallPayload{
				ToolCallID: rec.ToolCallID,
				Name:       rec.ToolName,
				Args:       rec.args(),
				Status:     protocol.ToolCallStarted,
			},
			Raw: raw,
		}, true

	case "tool_execution_end":
		var rec piToolEvent
		if err := json.Unmarshal(raw, &rec); err != nil {
			return protocol.Event{}, false
		}
		payload := protocol.ToolCallPayload{
			ToolCallID: rec.ToolCallID,
			Name:       rec.ToolName,
			Args:       rec.args(),
			Status:     protocol.ToolCallCompleted,
			Result:     rec.text(),
		}
		if rec.IsError {
			// A failed call keeps its output as the error: that is what the
			// model was shown, and what the replay should show too.
			payload.Status = protocol.ToolCallFailed
			payload.Error = payload.Result
			payload.Result = ""
		}
		return protocol.Event{
			Type:     protocol.EventToolCall,
			CausedBy: rec.ToolCallID,
			Payload:  payload,
			Raw:      raw,
		}, true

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

// piUsage is Pi's provider-reported usage block.
type piUsage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cacheRead"`
	CacheWrite int `json:"cacheWrite"`
	Cost       struct {
		Total float64 `json:"total"`
	} `json:"cost"`
}

// reported distinguishes "the provider said nothing" from "the provider said
// zero": both decode to the same struct, and only the first should be dropped.
func (u piUsage) reported() bool {
	return u.Input != 0 || u.Output != 0 || u.CacheRead != 0 || u.CacheWrite != 0
}

func (u piUsage) payload() protocol.UsagePayload {
	return protocol.UsagePayload{
		InputTokens:  u.Input,
		OutputTokens: u.Output,
		CacheRead:    u.CacheRead,
		CacheWrite:   u.CacheWrite,
		CostUSD:      u.Cost.Total,
	}
}

// piToolEvent is the shared shape of tool_execution_start/end.
type piToolEvent struct {
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Args       json.RawMessage `json:"args"`
	Result     *struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"result"`
	IsError bool `json:"isError"`
}

func (e piToolEvent) args() json.RawMessage {
	if len(e.Args) == 0 {
		return nil
	}
	return e.Args
}

// text is the human-readable output of a call: Pi returns MCP-shaped content
// blocks, and the text blocks are what a replay can show.
func (e piToolEvent) text() string {
	if e.Result == nil {
		return ""
	}
	parts := make([]string, 0, len(e.Result.Content))
	for _, c := range e.Result.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}
