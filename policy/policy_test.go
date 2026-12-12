package policy_test

import (
	"context"
	"testing"

	"github.com/lipstick-dev/lipstick/policy"
	"github.com/lipstick-dev/lipstick/protocol"
)

func TestModes(t *testing.T) {
	ctx := context.Background()
	req := policy.Request{Title: "ls"}
	if got := policy.New(policy.Allow, nil).Decide(ctx, req); got != protocol.DecisionAllowOnce {
		t.Fatalf("allow mode = %s", got)
	}
	if got := policy.New(policy.Deny, nil).Decide(ctx, req); got != protocol.DecisionDeny {
		t.Fatalf("deny mode = %s", got)
	}
	if got := policy.New(policy.Ask, nil).Decide(ctx, req); got != protocol.DecisionDeny {
		t.Fatalf("ask without escalation = %s, want deny", got)
	}
	if got := policy.New("typo", nil).Decide(ctx, req); got != protocol.DecisionDeny {
		t.Fatalf("unknown mode = %s, want deny", got)
	}
}

func TestRulesBeatModeAndDenyBeatsAllow(t *testing.T) {
	ctx := context.Background()
	e := policy.New(policy.Deny, []policy.Rule{
		{TitlePrefix: "git status", Decision: protocol.DecisionAllowOnce},
		{TitlePrefix: "git", Decision: protocol.DecisionDeny},
	})
	if got := e.Decide(ctx, policy.Request{Title: "git status"}); got != protocol.DecisionDeny {
		t.Fatalf("deny rule must win: %s", got)
	}
	if got := e.Decide(ctx, policy.Request{Title: "ls"}); got != protocol.DecisionDeny {
		t.Fatalf("unmatched action ignored the mode: %s", got)
	}

	// A matching allow rule overrides the deny mode; rules come first.
	e = policy.New(policy.Deny, []policy.Rule{{TitlePrefix: "make test", Decision: protocol.DecisionAllowOnce}})
	if got := e.Decide(ctx, policy.Request{Title: "make test"}); got != protocol.DecisionAllowOnce {
		t.Fatalf("allow rule lost to mode: %s", got)
	}
}

func TestToolRuleAndEscalation(t *testing.T) {
	ctx := context.Background()
	called := false
	e := policy.New(policy.Ask, []policy.Rule{
		{Tool: "ws__fs_read", Decision: protocol.DecisionAllowOnce},
	})
	e.Escalate = func(context.Context, policy.Request) protocol.ApprovalDecision {
		called = true
		return protocol.DecisionAllowSession
	}
	if got := e.Decide(ctx, policy.Request{Tool: "ws__fs_read"}); got != protocol.DecisionAllowOnce {
		t.Fatalf("tool rule = %s", got)
	}
	if called {
		t.Fatal("escalated even though a rule matched")
	}
	if got := e.Decide(ctx, policy.Request{Title: "rm -rf /"}); got != protocol.DecisionAllowSession {
		t.Fatalf("escalation = %s", got)
	}
	if !called {
		t.Fatal("escalation path not used")
	}
}

func TestEmptyRuleDoesNotMatchEverything(t *testing.T) {
	e := policy.New(policy.Deny, []policy.Rule{{Decision: protocol.DecisionAllowOnce}})
	if got := e.Decide(context.Background(), policy.Request{Title: "anything"}); got != protocol.DecisionDeny {
		t.Fatalf("empty rule matched: %s", got)
	}
}
