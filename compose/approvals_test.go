package compose

import (
	"context"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/host"
	"github.com/lipstick-dev/lipstick/protocol"
)

// The engine applies the definition before any human is involved.
func TestApprovalEngineRulesAndMode(t *testing.T) {
	ctx := context.Background()
	def := agent.Definition{
		Approvals: agent.ApprovalsAsk,
		ApprovalPolicy: &agent.ApprovalPolicy{
			Allow: []string{"git status"},
			Deny:  []string{"rm -rf"},
		},
	}
	decide := approvalEngine(def, host.NewBroker())

	if got := decide(ctx, protocol.ApprovalRequestPayload{Title: "rm -rf /"}); got != protocol.DecisionDeny {
		t.Fatalf("deny rule = %s", got)
	}
	if got := decide(ctx, protocol.ApprovalRequestPayload{Title: "git status"}); got != protocol.DecisionAllowOnce {
		t.Fatalf("allow rule = %s", got)
	}

	// allow mode answers without escalation.
	def.Approvals = agent.ApprovalsAllow
	if got := approvalEngine(def, host.NewBroker())(ctx, protocol.ApprovalRequestPayload{Title: "anything"}); got != protocol.DecisionAllowOnce {
		t.Fatalf("allow mode = %s", got)
	}
}

// An unmatched request under "ask" goes to the broker. With no surface and a
// short context, the broker cancels rather than pretending consent.
func TestApprovalEngineEscalatesAndCancels(t *testing.T) {
	def := agent.Definition{Approvals: agent.ApprovalsAsk}
	decide := approvalEngine(def, host.NewBroker())

	ctx, cancel := context.WithTimeout(context.Background(), 50e6) // 50ms
	defer cancel()
	if got := decide(ctx, protocol.ApprovalRequestPayload{ApprovalID: "a1", Title: "touch file"}); got != protocol.DecisionCancel {
		t.Fatalf("unanswered escalation = %s, want cancel", got)
	}
}

// A human answer through the broker reaches the waiting handler.
func TestApprovalEngineAcceptsHumanDecision(t *testing.T) {
	broker := host.NewBroker()
	decide := approvalEngine(agent.Definition{Approvals: agent.ApprovalsAsk}, broker)
	got := make(chan protocol.ApprovalDecision, 1)
	go func() {
		got <- decide(context.Background(), protocol.ApprovalRequestPayload{ApprovalID: "a1", Title: "deploy"})
	}()
	// Resolve may arrive before the handler registers; the broker remembers it.
	if err := broker.Resolve(context.Background(), "s1", "a1", protocol.DecisionAllowSession, "ok"); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-got:
		if d != protocol.DecisionAllowSession {
			t.Fatalf("decision = %s", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler never returned")
	}
}
