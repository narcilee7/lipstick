package claude

import (
	"encoding/json"
	"strings"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/protocol"
)

// mcpPrefix is how Claude Code names a tool it reaches through an MCP server:
// `mcp__<server>__<tool>`. Its own ingress reports the tools lipstick exposes,
// so every workspace and connector tool arrives as
// `mcp__lipstick__ws__fs_read` / `mcp__lipstick__github__create_issue`.
const mcpPrefix = "mcp__"

// ingressServer is lipstick's own MCP server name in the engine's config
// (the name the resource binder writes). Tools from it are lipstick's tools,
// not a third party's, and are named the way every other surface names them.
const ingressServer = "lipstick"

// convertMessage maps one stream-json SDK message onto canonical events.
//
// Shapes come from a recorded run on 2.1.318, not from the SDK's typings alone:
// the fields that matter here (tool_result carrying `is_error`, the
// `mcp__server__tool` tool naming, `thinking` blocks) are exactly the ones a
// driver gets wrong by assuming.
func convertMessage(raw json.RawMessage, captureSessionID func(string), version string, caps harness.CapabilitySet) []protocol.Event {
	return convert(raw, captureSessionID, version, caps, nil)
}

// convert is convertMessage with the tool-name table the runtime keeps. A
// tool_result frame carries only `tool_use_id`; without the table the durable
// record says "tool_call completed" with no name, and a replay cannot say what
// ran.
func convert(raw json.RawMessage, captureSessionID func(string), version string, caps harness.CapabilitySet, names map[string]string) []protocol.Event {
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
					Type     string          `json:"type"`
					Text     string          `json:"text"`
					Thinking string          `json:"thinking"`
					ID       string          `json:"id"`
					Name     string          `json:"name"`
					Input    json.RawMessage `json:"input"`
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
			case "thinking":
				out = append(out, protocol.Event{
					Type:    protocol.EventThoughtDelta,
					Payload: protocol.TextDeltaPayload{Delta: b.Thinking},
					Raw:     raw,
				})
			case "tool_use":
				name := canonicalToolName(b.Name)
				if names != nil && b.ID != "" {
					names[b.ID] = name
				}
				out = append(out, protocol.Event{
					Type:     protocol.EventToolCall,
					CausedBy: b.ID,
					Payload: protocol.ToolCallPayload{
						ToolCallID: b.ID,
						Name:       name,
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
					Type      string          `json:"type"`
					ToolUseID string          `json:"tool_use_id"`
					Content   json.RawMessage `json:"content"`
					IsError   bool            `json:"is_error"`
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
			payload := protocol.ToolCallPayload{
				ToolCallID: b.ToolUseID,
				Status:     protocol.ToolCallCompleted,
				Result:     toolResultText(b.Content),
			}
			if names != nil {
				payload.Name = names[b.ToolUseID]
				delete(names, b.ToolUseID)
			}
			if b.IsError {
				// The engine already decided this failed; the record has to say
				// so, or a replay shows a confident "completed".
				payload.Status = protocol.ToolCallFailed
				payload.Error = payload.Result
				payload.Result = ""
			}
			out = append(out, protocol.Event{
				Type:     protocol.EventToolCall,
				CausedBy: b.ToolUseID,
				Payload:  payload,
				Raw:      raw,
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
	}
	return nil
}

// canonicalToolName turns the engine's MCP naming back into the name every
// other surface uses.
//
//	Bash                                   → bash
//	mcp__lipstick__ws__fs_read             → ws__fs_read
//	mcp__lipstick__github__create_issue    → github__create_issue
//	mcp__web-reader__webReader             → mcp__web-reader__webReader
//
// The last line is the important half: a server the user configured outside
// lipstick keeps its namespaced name, because claiming it as ours would make
// an approval rule look like it covers a tool it does not.
func canonicalToolName(name string) string {
	if !strings.HasPrefix(name, mcpPrefix) {
		// Claude's builtin tools are capitalised ("Bash", "Read"); lipstick's
		// policy and the other drivers use lower case.
		switch name {
		case "Bash":
			return "bash"
		}
		return name
	}
	rest := strings.TrimPrefix(name, mcpPrefix)
	server, tool, ok := strings.Cut(rest, "__")
	if !ok || server != ingressServer {
		return name
	}
	return tool
}

// toolResultText is what a person and a model would read: the string form when
// the content is a plain string, the text blocks when it is a block array.
//
// The previous version marshalled the content back to JSON, so a stable log
// line read `"       4 /tmp/x"` — quotes included, which is exactly the kind of
// thing that makes a replay feel like a debug dump.
func toolResultText(content json.RawMessage) string {
	if len(content) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) == nil {
		parts := make([]string, 0, len(blocks))
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
				continue
			}
			parts = append(parts, "["+b.Type+"]")
		}
		return strings.Join(parts, "\n")
	}
	return string(content)
}
