package codex

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lipstick-dev/lipstick/protocol"
)

// convertNotification maps app-server notifications onto canonical events.
//
// The shapes come from `codex app-server generate-json-schema` and from a
// recorded run, not from guessing. That distinction is the whole reason this
// file was rewritten: the previous version read `item.itemType`, while the wire
// field is `item.type`, so *every* item lifecycle frame was dropped and a
// Codex session's log contained the answer and none of the actions. A wrong
// field name fails silently by design here (unknown item types are skipped), so
// the only defence is mapping against the schema and testing recorded frames.
//
// Mapped items (ThreadItem variants):
//
//	commandExecution → tool_call (bash), started + completed, with output
//	fileChange       → tool_call (apply_patch)
//	mcpToolCall      → tool_call (server__tool) — the tools this framework
//	                   exists to expose
//	webSearch        → tool_call (web_search)
//	reasoning        → thought_delta (ephemeral)
//	agentMessage     → text_delta (ephemeral)
//
// Skipped on purpose: userMessage/hookPrompt (echoes of what we sent), plan and
// subAgentActivity (state, not actions), contextCompaction (no canonical event
// yet). turn/started and turn/completed are handled in the runtime, which owns
// the two-level end semantics.
func convertNotification(method string, params json.RawMessage) (protocol.Event, bool) {
	switch method {
	case "item/started":
		var p struct {
			Item item `json:"item"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return protocol.Event{}, false
		}
		payload, ok := p.Item.toolCall(protocol.ToolCallStarted)
		if !ok {
			return protocol.Event{}, false
		}
		return protocol.Event{Type: protocol.EventToolCall, CausedBy: p.Item.ID, Payload: payload, Raw: params}, true

	case "item/completed":
		var p struct {
			Item item `json:"item"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return protocol.Event{}, false
		}
		status := protocol.ToolCallCompleted
		if p.Item.failed() {
			status = protocol.ToolCallFailed
		}
		payload, ok := p.Item.toolCall(status)
		if !ok {
			return protocol.Event{}, false
		}
		return protocol.Event{Type: protocol.EventToolCall, CausedBy: p.Item.ID, Payload: payload, Raw: params}, true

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

	case "item/reasoning/textDelta":
		var p struct {
			Delta string `json:"delta"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return protocol.Event{}, false
		}
		return protocol.Event{
			Type:    protocol.EventThoughtDelta,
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
		// Command output is a progress signal: ephemeral by contract, so a
		// chatty command cannot rewrite a durable record hundreds of times.
		return protocol.Event{
			Type:    protocol.EventProgress,
			Payload: protocol.ProgressPayload{Message: p.Delta},
			Raw:     params,
		}, true

	case "thread/tokenUsage/updated":
		// The budget brake charges from usage events; without this mapping
		// `budget:` is silently unenforced on Codex. `last` is the most recent
		// response's usage, so summing the frames of a turn equals its total
		// (verified against a recorded run: 10571 + 10631 = 21202 = `total`).
		var p struct {
			Usage struct {
				Last breakdown `json:"last"`
			} `json:"tokenUsage"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return protocol.Event{}, false
		}
		if !p.Usage.Last.reported() {
			return protocol.Event{}, false
		}
		return protocol.Event{
			Type:    protocol.EventUsage,
			Payload: p.Usage.Last.payload(),
			Raw:     params,
		}, true
	}
	return protocol.Event{}, false
}

// breakdown is TokenUsageBreakdown from the app-server schema.
type breakdown struct {
	InputTokens           int `json:"inputTokens"`
	CachedInputTokens     int `json:"cachedInputTokens"`
	CacheWriteInputTokens int `json:"cacheWriteInputTokens"`
	OutputTokens          int `json:"outputTokens"`
	ReasoningOutputTokens int `json:"reasoningOutputTokens"`
	TotalTokens           int `json:"totalTokens"`
}

func (b breakdown) reported() bool {
	return b.InputTokens != 0 || b.OutputTokens != 0 || b.CachedInputTokens != 0
}

func (b breakdown) payload() protocol.UsagePayload {
	return protocol.UsagePayload{
		InputTokens:  b.InputTokens,
		OutputTokens: b.OutputTokens,
		CacheRead:    b.CachedInputTokens,
		CacheWrite:   b.CacheWriteInputTokens,
	}
}

// item is the flat ThreadItem payload. Every variant shares `id` and `type`;
// the rest is per variant, which is why the fields are all here and the
// conversion switches on Type.
type item struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Status string `json:"status"`

	// commandExecution
	Command          string  `json:"command"`
	AggregatedOutput *string `json:"aggregatedOutput"`
	ExitCode         *int    `json:"exitCode"`

	// fileChange
	Changes json.RawMessage `json:"changes"`

	// mcpToolCall
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Result    *struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`

	// webSearch
	Query string `json:"query"`

	// agentMessage
	Text string `json:"text"`
}

// toolCall turns an item into a canonical tool call. Items that are not
// actions (messages, reasoning, plans) return false: a log that records "the
// model thought about it" as a tool call is noise, not audit.
func (it item) toolCall(status protocol.ToolCallStatus) (protocol.ToolCallPayload, bool) {
	switch it.Type {
	case "commandExecution":
		p := protocol.ToolCallPayload{
			ToolCallID: it.ID,
			Name:       "bash",
			Args:       object("command", it.Command),
			Status:     status,
		}
		if status != protocol.ToolCallStarted {
			output := ""
			if it.AggregatedOutput != nil {
				output = *it.AggregatedOutput
			}
			it.applyOutcome(&p, output)
		}
		return p, true

	case "fileChange":
		p := protocol.ToolCallPayload{
			ToolCallID: it.ID,
			Name:       "apply_patch",
			Args:       it.Changes,
			Status:     status,
		}
		if status != protocol.ToolCallStarted {
			it.applyOutcome(&p, "")
		}
		return p, true

	case "mcpToolCall":
		// The server prefix is the same one connectors expose, so an approval
		// rule written for `github__` matches here too.
		name := it.Tool
		if it.Server != "" {
			name = it.Server + "__" + it.Tool
		}
		p := protocol.ToolCallPayload{
			ToolCallID: it.ID,
			Name:       name,
			Args:       it.Arguments,
			Status:     status,
		}
		if status != protocol.ToolCallStarted {
			it.applyOutcome(&p, it.mcpText())
		}
		return p, true

	case "webSearch":
		p := protocol.ToolCallPayload{
			ToolCallID: it.ID,
			Name:       "web_search",
			Args:       object("query", it.Query),
			Status:     status,
		}
		return p, true
	}
	return protocol.ToolCallPayload{}, false
}

// applyOutcome puts the result where a replay can show it, and separates a
// failure from an empty success.
func (it item) applyOutcome(p *protocol.ToolCallPayload, output string) {
	if it.Error != nil && it.Error.Message != "" {
		p.Error = it.Error.Message
		return
	}
	if it.failed() {
		if output != "" {
			p.Error = output
			return
		}
		if it.ExitCode != nil {
			p.Error = fmt.Sprintf("exit code %d", *it.ExitCode)
			return
		}
		p.Error = it.Status
		return
	}
	p.Result = output
}

// failed reports a non-success outcome across the item variants that carry a
// status: commandExecution uses "completed"/"failed"/"declined", the others
// report "failed".
func (it item) failed() bool {
	if it.Status == "failed" || it.Status == "declined" {
		return true
	}
	return it.ExitCode != nil && *it.ExitCode != 0
}

func object(key, value string) json.RawMessage {
	b, err := json.Marshal(map[string]string{key: value})
	if err != nil {
		return nil
	}
	return b
}

// mcpText is what a replay can show of an MCP tool result: the text blocks.
// The content array is MCP-shaped, so anything not text is summarised rather
// than dropped silently.
func (it item) mcpText() string {
	if it.Result == nil {
		return ""
	}
	parts := make([]string, 0, len(it.Result.Content))
	for _, c := range it.Result.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
			continue
		}
		parts = append(parts, "["+c.Type+"]")
	}
	return strings.Join(parts, "\n")
}
