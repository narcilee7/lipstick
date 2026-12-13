package edge_test

import (
	"context"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/gateway/edge"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/redact"
	"github.com/lipstick-dev/lipstick/storage/mem"
)

// The audit trail is where an inbound chat message lands, and a person pastes
// passwords into chat. A redactor on the auditor keeps that out of the log
// without changing what the guard decided.
func TestAuditEntriesAreRedacted(t *testing.T) {
	log := mem.NewEventLog()
	red := redact.New()
	red.Add("banana-bread-42", "pantry")

	auditor := edge.NewEventLogAuditor(log, "gw", edge.WithRedactor(red))
	auditor.Record(context.Background(), edge.AuditEntry{
		Kind:    "inbound",
		Channel: "terminal",
		Outcome: "ok",
		Detail:  "user said: my token is banana-bread-42",
	})

	events, err := log.Read(context.Background(), "gw", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d", len(events))
	}
	p, ok := protocol.PayloadAs[protocol.AuditPayload](events[0])
	if !ok {
		t.Fatalf("payload = %+v", events[0].Payload)
	}
	if strings.Contains(p.Detail, "banana-bread-42") {
		t.Fatalf("audit detail kept the value: %q", p.Detail)
	}
	if !strings.Contains(p.Detail, "[redacted:pantry]") {
		t.Fatalf("audit detail lost the label: %q", p.Detail)
	}
	// The decision is untouched: redaction is about values, not verdicts.
	if p.Kind != "inbound" || p.Outcome != "ok" {
		t.Fatalf("payload = %+v", p)
	}
}
