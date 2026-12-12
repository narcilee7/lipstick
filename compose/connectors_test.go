package compose

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/credential"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/host"
	"github.com/lipstick-dev/lipstick/protocol"
)

func githubDef(mode agent.ApprovalsMode, allow []string) agent.Definition {
	return agent.Definition{
		Name:      "a",
		Harness:   "fake",
		Approvals: mode,
		ApprovalPolicy: &agent.ApprovalPolicy{
			Allow: allow,
		},
		Connectors: []agent.Connector{{
			Name:   "github",
			Secret: "github",
			MCP: &agent.MCPEnvironment{
				Command: []string{"github-mcp"},
				Env:     map[string]string{"GITHUB_TOKEN": "${secret:github}"},
			},
		}},
	}
}

func TestConnectorSecretReachesTheServerAndRevokeClosesIt(t *testing.T) {
	ctx := context.Background()
	store, err := credential.OpenFile(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "github", "tok-1"); err != nil {
		t.Fatal(err)
	}
	envs, err := buildConnectors(githubDef(agent.ApprovalsAsk, nil), store)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := envs[0].Open(ctx, environment.SessionSpec{ID: "run"})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := sess.ToolSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sources[0].Name != "github" || sources[0].Env["GITHUB_TOKEN"] != "tok-1" {
		t.Fatalf("source = %+v", sources[0])
	}

	if err := store.Delete(ctx, "github"); err != nil {
		t.Fatal(err)
	}
	if _, err := buildConnectors(githubDef(agent.ApprovalsAsk, nil), store); err == nil {
		t.Fatal("revoked secret still signed the connector in")
	}
}

func TestConnectorGuardNamesTheConsequence(t *testing.T) {
	ctx := context.Background()
	deny := connectorGuard(githubDef(agent.ApprovalsDeny, []string{"github__list"}), host.NewBroker(), &eventPublisher{}, "s1")
	if err := deny(ctx, "ws__fs_read", nil); err != nil {
		t.Fatalf("workspace tool was gated: %v", err)
	}
	if err := deny(ctx, "github__list_issues", nil); err != nil {
		t.Fatalf("allowed prefix was refused: %v", err)
	}
	if err := deny(ctx, "github__create_issue", nil); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("create = %v, want refused", err)
	}

	broker := host.NewBroker()
	pub := &eventPublisher{}
	seen := make(chan protocol.Event, 4)
	pub.bind(func(ev protocol.Event) { seen <- ev })
	ask := connectorGuard(githubDef(agent.ApprovalsAsk, nil), broker, pub, "s1")

	done := make(chan error, 1)
	go func() {
		done <- ask(ctx, "github__create_issue", nil)
	}()
	var req protocol.ApprovalRequestPayload
	select {
	case ev := <-seen:
		p, ok := ev.Payload.(protocol.ApprovalRequestPayload)
		if !ok || ev.Type != protocol.EventApprovalRequest {
			t.Fatalf("first event = %+v", ev)
		}
		req = p
	case <-time.After(2 * time.Second):
		t.Fatal("ask mode did not publish an approval")
	}
	if req.Title != "github__create_issue" {
		t.Fatalf("title = %q", req.Title)
	}
	if err := broker.Resolve(ctx, "s1", req.ApprovalID, protocol.DecisionAllowOnce, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("approval did not release the tool call")
	}
}
