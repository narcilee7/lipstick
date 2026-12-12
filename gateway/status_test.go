package gateway_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/channel/fake"
	"github.com/lipstick-dev/lipstick/gateway"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage"
)

func TestStatusReportsWorkingAndBlocked(t *testing.T) {
	f := newFixture(t, fake.AllCaps(), func(cfg *gateway.Config) {
		cfg.Phase = func(id string) string {
			if id == "s1" {
				return "working"
			}
			return "idle"
		}
	})
	ctx := context.Background()
	now := time.Now()
	if err := f.registry.Sessions().Upsert(ctx, storage.SessionRecord{
		ID: "s1", AgentInstanceID: "main", Name: "main", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "status")); err != nil {
		t.Fatal(err)
	}
	if len(f.sink.turns()) != 0 {
		t.Fatal("status reached the agent")
	}
	sent := f.ch.Sent()
	if len(sent) != 1 || !strings.Contains(sent[0].Text(), "main: working") || !strings.Contains(sent[0].Text(), "s1: working") {
		t.Fatalf("sent = %+v", sent)
	}

	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "hello")); err != nil {
		t.Fatal(err)
	}
	turns := f.sink.turns()
	if err := f.svc.DispatchEvent(ctx, turns[0].sessionID, protocol.Event{
		Type:    protocol.EventApprovalRequest,
		Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap1", Title: "send"},
	}); err != nil {
		t.Fatal(err)
	}
	act, err := f.svc.Activity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if act.Phase != "blocked" {
		t.Fatalf("activity = %+v", act)
	}
}
