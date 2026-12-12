package protocol

import (
	"encoding/json"
	"testing"
)

// Every durable event type must round-trip through JSON with its concrete type,
// or replay after a restart silently downgrades payloads to maps.
func TestPayloadRoundTrip(t *testing.T) {
	cases := []struct {
		typ     EventType
		payload any
		check   func(t *testing.T, got any)
	}{
		{EventSystemInit, SystemInitPayload{
			Harness: "pi", HarnessVersion: "1.2.3", Model: "claude-sonnet-4",
			Capabilities: map[string]bool{"streaming": true},
		}, func(t *testing.T, got any) {
			p, ok := got.(*SystemInitPayload)
			if !ok {
				t.Fatalf("type = %T", got)
			}
			if p.Harness != "pi" || p.Model != "claude-sonnet-4" || !p.Capabilities["streaming"] {
				t.Fatalf("payload = %+v", p)
			}
		}},
		{EventToolCall, ToolCallPayload{
			ToolCallID: "tc1", Name: "read_file", Args: json.RawMessage(`{"path":"a"}`),
			Status: ToolCallCompleted, Result: "ok",
		}, func(t *testing.T, got any) {
			p, ok := got.(*ToolCallPayload)
			if !ok {
				t.Fatalf("type = %T", got)
			}
			if p.ToolCallID != "tc1" || string(p.Args) != `{"path":"a"}` || p.Status != ToolCallCompleted {
				t.Fatalf("payload = %+v", p)
			}
		}},
		{EventApprovalRequest, ApprovalRequestPayload{
			ApprovalID: "ap-1", Kind: ApprovalCommandExecution, Title: "rm -rf dist",
			Detail: json.RawMessage(`{"cmd":"rm -rf dist"}`),
		}, func(t *testing.T, got any) {
			p, ok := got.(*ApprovalRequestPayload)
			if !ok {
				t.Fatalf("type = %T", got)
			}
			if p.ApprovalID != "ap-1" || p.Kind != ApprovalCommandExecution {
				t.Fatalf("payload = %+v", p)
			}
		}},
		{EventApprovalResolved, ApprovalResolvedPayload{
			ApprovalID: "ap-1", Decision: DecisionAllowOnce, Reason: "user",
		}, func(t *testing.T, got any) {
			p, ok := got.(*ApprovalResolvedPayload)
			if !ok {
				t.Fatalf("type = %T", got)
			}
			if p.Decision != DecisionAllowOnce || p.Reason != "user" {
				t.Fatalf("payload = %+v", p)
			}
		}},
		{EventTurnCompleted, TurnCompletedPayload{StopReason: "stop"}, func(t *testing.T, got any) {
			if p, ok := got.(*TurnCompletedPayload); !ok || p.StopReason != "stop" {
				t.Fatalf("payload = %#v", got)
			}
		}},
		{EventError, ErrorPayload{Message: "boom", Retryable: true}, func(t *testing.T, got any) {
			if p, ok := got.(*ErrorPayload); !ok || p.Message != "boom" || !p.Retryable {
				t.Fatalf("payload = %#v", got)
			}
		}},
		{EventUsage, UsagePayload{InputTokens: 10, OutputTokens: 20, CacheRead: 3, CacheWrite: 4, CostUSD: 0.5}, func(t *testing.T, got any) {
			if p, ok := got.(*UsagePayload); !ok || p.InputTokens != 10 || p.CostUSD != 0.5 {
				t.Fatalf("payload = %#v", got)
			}
		}},
		{EventSessionState, SessionStatePayload{Kind: SessionRebound, Detail: "harness exit"}, func(t *testing.T, got any) {
			if p, ok := got.(*SessionStatePayload); !ok || p.Kind != SessionRebound {
				t.Fatalf("payload = %#v", got)
			}
		}},
		{EventAudit, AuditPayload{Kind: "inbound", Principal: "p1", Channel: "telegram", Outcome: "ok"}, func(t *testing.T, got any) {
			if p, ok := got.(*AuditPayload); !ok || p.Kind != "inbound" || p.Channel != "telegram" {
				t.Fatalf("payload = %#v", got)
			}
		}},
		{EventTextDelta, TextDeltaPayload{Delta: "hi"}, func(t *testing.T, got any) {
			if p, ok := got.(*TextDeltaPayload); !ok || p.Delta != "hi" {
				t.Fatalf("payload = %#v", got)
			}
		}},
	}

	for _, tc := range cases {
		t.Run(string(tc.typ), func(t *testing.T) {
			raw, err := MarshalPayload(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			got, err := UnmarshalPayload(tc.typ, raw)
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, got)
		})
	}
}

// A log written by a newer lipstick must stay readable: unknown payloads come
// back as raw JSON instead of an error that would drop the record.
func TestUnknownPayloadTypeIsPreserved(t *testing.T) {
	raw := json.RawMessage(`{"whatever":1}`)
	got, err := UnmarshalPayload(EventType("future_event"), raw)
	if err != nil {
		t.Fatalf("unknown type errored: %v", err)
	}
	if string(got.(json.RawMessage)) != `{"whatever":1}` {
		t.Fatalf("payload = %v", got)
	}
}

func TestNilPayload(t *testing.T) {
	raw, err := MarshalPayload(nil)
	if err != nil || raw != nil {
		t.Fatalf("nil payload = %v, %v", raw, err)
	}
	got, err := UnmarshalPayload(EventTurnCompleted, nil)
	if err != nil || got != nil {
		t.Fatalf("nil raw = %v, %v", got, err)
	}
}

// The envelope is the wire format, so the field names are part of the contract.
func TestEventEnvelopeTags(t *testing.T) {
	seq := int64(7)
	ev := Event{
		Seq:       &seq,
		SessionID: "s1",
		RunID:     "r1",
		Type:      EventTurnCompleted,
		Payload:   TurnCompletedPayload{StopReason: "stop"},
	}
	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]json.RawMessage
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"seq", "session_id", "run_id", "type", "payload"} {
		if _, ok := back[key]; !ok {
			t.Fatalf("envelope missing %q: %s", key, data)
		}
	}
}

// PayloadAs must accept the three shapes a consumer can encounter: a live
// value, a live pointer (drivers build pointers), and a replayed event that only
// carries Raw JSON.
func TestPayloadAs(t *testing.T) {
	live := Event{Type: EventTextDelta, Payload: TextDeltaPayload{Delta: "a"}}
	if p, ok := PayloadAs[TextDeltaPayload](live); !ok || p.Delta != "a" {
		t.Fatalf("value payload = %+v, %v", p, ok)
	}

	ptr := Event{Type: EventTextDelta, Payload: &TextDeltaPayload{Delta: "b"}}
	if p, ok := PayloadAs[TextDeltaPayload](ptr); !ok || p.Delta != "b" {
		t.Fatalf("pointer payload = %+v, %v", p, ok)
	}

	raw, err := MarshalPayload(TextDeltaPayload{Delta: "c"})
	if err != nil {
		t.Fatal(err)
	}
	replayed := Event{Type: EventTextDelta, Raw: raw}
	if p, ok := PayloadAs[TextDeltaPayload](replayed); !ok || p.Delta != "c" {
		t.Fatalf("replayed payload = %+v, %v", p, ok)
	}
}
