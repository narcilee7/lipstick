package acp

import (
	"encoding/json"

	"github.com/lipstick-dev/lipstick/protocol"
)

// Conversion from ACP updates to our canonical events.
//
// This is the whole reason delegation is worth doing: an external agent's work
// becomes rows in our event log, so it is replayable and auditable next to our
// own turns. Updates we cannot express are preserved in Raw rather than dropped
// silently, because "the delegated agent did something we did not record" is
// exactly the gap an audit trail must not have.

// EventsFrom converts one session/update into zero or more canonical events.
// An empty result means the update carries nothing we record (cursor moves,
// plan changes) — the caller may still keep the raw frame.
func EventsFrom(sessionID string, update map[string]any) []protocol.Event {
	if update == nil {
		return nil
	}
	kind, _ := update["sessionUpdate"].(string)
	switch kind {
	case "agent_message_chunk":
		if text, ok := contentText(update); ok && text != "" {
			return []protocol.Event{{
				SessionID: sessionID,
				Type:      protocol.EventTextDelta,
				Payload:   protocol.TextDeltaPayload{Delta: text},
			}}
		}
	case "agent_thought_chunk":
		if text, ok := contentText(update); ok && text != "" {
			return []protocol.Event{{
				SessionID: sessionID,
				Type:      protocol.EventThoughtDelta,
				Payload:   protocol.TextDeltaPayload{Delta: text},
			}}
		}
	case "tool_call", "tool_call_update":
		return toolCallEvents(sessionID, update)
	case "usage_update":
		if usage, ok := update["usage"].(map[string]any); ok {
			return []protocol.Event{{
				SessionID: sessionID,
				Type:      protocol.EventUsage,
				Payload: &protocol.UsagePayload{
					InputTokens:  asInt(usage["inputTokens"]),
					OutputTokens: asInt(usage["outputTokens"]),
				},
			}}
		}
	case "current_mode_update":
		if mode, ok := update["modeId"].(string); ok {
			return []protocol.Event{{
				SessionID: sessionID,
				Type:      protocol.EventSessionState,
				Payload:   &protocol.SessionStatePayload{Kind: protocol.SessionStateKind("mode"), Detail: mode},
			}}
		}
	}
	return nil
}

// toolCallEvents maps ACP's tool call shapes onto our upsert-by-id record.
func toolCallEvents(sessionID string, update map[string]any) []protocol.Event {
	id, _ := update["toolCallId"].(string)
	if id == "" {
		return nil
	}
	status := protocol.ToolCallRunning
	switch s, _ := update["status"].(string); s {
	case "pending":
		status = protocol.ToolCallStarted
	case "completed":
		status = protocol.ToolCallCompleted
	case "failed":
		status = protocol.ToolCallFailed
	case "in_progress":
		status = protocol.ToolCallRunning
	}
	name, _ := update["title"].(string)
	payload := &protocol.ToolCallPayload{
		ToolCallID: id,
		Name:       name,
		Status:     status,
	}
	// Raw keeps the provider-specific detail (diffs, terminal ids) that our
	// canonical payload does not model.
	if raw, err := json.Marshal(update); err == nil {
		return []protocol.Event{{
			SessionID: sessionID,
			Type:      protocol.EventToolCall,
			Payload:   payload,
			Raw:       raw,
		}}
	}
	return []protocol.Event{{SessionID: sessionID, Type: protocol.EventToolCall, Payload: payload}}
}

// contentText pulls the text out of a content chunk.
func contentText(update map[string]any) (string, bool) {
	content, ok := update["content"].(map[string]any)
	if !ok {
		return "", false
	}
	text, ok := content["text"].(string)
	return text, ok
}

func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	default:
		return 0
	}
}

// TextFromUpdate is the same extraction for callers that only want the
// assistant text (delegation result assembly).
func TextFromUpdate(update map[string]any) (string, bool) {
	if kind, _ := update["sessionUpdate"].(string); kind != "agent_message_chunk" {
		return "", false
	}
	return contentText(update)
}
