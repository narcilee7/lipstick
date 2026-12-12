package acp

import (
	"testing"

	"github.com/lipstick-dev/lipstick/protocol"
)

// The mapping is the contract: if a delegated agent's work does not become our
// events, the audit trail has a hole exactly where a foreign agent acted.
func TestEventsFromMapsContentChunks(t *testing.T) {
	events := EventsFrom("s1", map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": "hello"},
	})
	if len(events) != 1 || events[0].Type != protocol.EventTextDelta {
		t.Fatalf("events = %+v", events)
	}
	if p := events[0].Payload.(protocol.TextDeltaPayload); p.Delta != "hello" {
		t.Fatalf("delta = %q", p.Delta)
	}

	thought := EventsFrom("s1", map[string]any{
		"sessionUpdate": "agent_thought_chunk",
		"content":       map[string]any{"type": "text", "text": "hmm"},
	})
	if len(thought) != 1 || thought[0].Type != protocol.EventThoughtDelta {
		t.Fatalf("thought = %+v", thought)
	}
	// Empty chunks would otherwise create durable noise.
	if got := EventsFrom("s1", map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": ""},
	}); len(got) != 0 {
		t.Fatalf("empty chunk produced %+v", got)
	}
}

func TestEventsFromMapsToolCallsAsUpserts(t *testing.T) {
	start := EventsFrom("s1", map[string]any{
		"sessionUpdate": "tool_call", "toolCallId": "tc1", "title": "read_file", "status": "pending",
	})
	if len(start) != 1 || start[0].Type != protocol.EventToolCall {
		t.Fatalf("start = %+v", start)
	}
	p := start[0].Payload.(*protocol.ToolCallPayload)
	if p.ToolCallID != "tc1" || p.Status != protocol.ToolCallStarted || p.Name != "read_file" {
		t.Fatalf("payload = %+v", p)
	}

	done := EventsFrom("s1", map[string]any{
		"sessionUpdate": "tool_call_update", "toolCallId": "tc1", "status": "completed",
	})
	if len(done) != 1 {
		t.Fatalf("done = %+v", done)
	}
	if dp := done[0].Payload.(*protocol.ToolCallPayload); dp.Status != protocol.ToolCallCompleted {
		t.Fatalf("status = %q", dp.Status)
	}
	// Both carry the same id, which is what makes them an upsert on our side.
	if dp := done[0].Payload.(*protocol.ToolCallPayload); dp.ToolCallID != "tc1" {
		t.Fatalf("id = %q", dp.ToolCallID)
	}
	// Raw keeps provider-specific detail we do not model.
	if len(done[0].Raw) == 0 {
		t.Fatal("raw update not preserved")
	}
}

func TestEventsFromMapsUsageAndMode(t *testing.T) {
	usage := EventsFrom("s1", map[string]any{
		"sessionUpdate": "usage_update",
		"usage":         map[string]any{"inputTokens": float64(10), "outputTokens": float64(2)},
	})
	if len(usage) != 1 || usage[0].Type != protocol.EventUsage {
		t.Fatalf("usage = %+v", usage)
	}
	if u := usage[0].Payload.(*protocol.UsagePayload); u.InputTokens != 10 || u.OutputTokens != 2 {
		t.Fatalf("usage payload = %+v", u)
	}

	mode := EventsFrom("s1", map[string]any{"sessionUpdate": "current_mode_update", "modeId": "plan"})
	if len(mode) != 1 || mode[0].Type != protocol.EventSessionState {
		t.Fatalf("mode = %+v", mode)
	}
}

// Updates we cannot express must not fabricate events.
func TestEventsFromIgnoresUnknownUpdates(t *testing.T) {
	for name, update := range map[string]map[string]any{
		"nil":      nil,
		"unknown":  {"sessionUpdate": "cursor_update"},
		"no kind":  {},
		"tool w/o": {"sessionUpdate": "tool_call"},
	} {
		if got := EventsFrom("s1", update); len(got) != 0 {
			t.Fatalf("%s produced %+v", name, got)
		}
	}
}
