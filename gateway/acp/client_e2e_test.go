package acp_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/gateway/acp"
	"github.com/lipstick-dev/lipstick/gateway/acp/local"
)

// TestRealAgent drives our ACP client against a real external agent, which is
// the only way to know the reverse calls are shaped the way agents expect.
//
// Skipped by default: it needs an adapter installed and network access.
//
//	LIPSTICK_ACP_AGENT="npx -y claude-agent-acp" go test -run TestRealAgent -v ./gateway/acp/
func TestRealAgent(t *testing.T) {
	spec := os.Getenv("LIPSTICK_ACP_AGENT")
	if spec == "" {
		t.Skip("set LIPSTICK_ACP_AGENT to a command that speaks ACP on stdio")
	}
	fields := strings.Fields(spec)
	if len(fields) == 0 {
		t.Fatal("empty agent command")
	}

	work := t.TempDir()
	real, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "PLATYPUS-7731"
	if err := os.WriteFile(filepath.Join(real, "secret.txt"), []byte("the code is "+secret), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, fields[0], fields[1:]...)
	cmd.Dir = real
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	go func() { _, _ = stderr.Read(make([]byte, 4096)) }()

	client, err := acp.Dial(ctx, stdout, stdin, acp.Implementation{Name: "lipstick", Version: "test"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = client.Close() }()

	fs, err := local.NewFS(real)
	if err != nil {
		t.Fatal(err)
	}
	terms, err := local.NewTerminals(real, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = terms.Close(context.Background()) }()

	client.Files = fs
	client.Terminals = terms
	// Approve reads and commands: the point here is the transport, not policy.
	client.Permission = acp.PermissionApproverFunc(func(_ context.Context, req acp.PermissionRequest) acp.PermissionResponse {
		return acp.PermissionResponse{Outcome: acp.PermissionOutcome{
			Outcome: acp.PermissionOutcomeSelect, OptionID: acp.PermissionAllowOnce,
		}}
	})

	var mu sync.Mutex
	var said strings.Builder
	client.OnUpdate = func(env acp.SessionUpdateEnvelope) {
		update, ok := env.Update.(map[string]any)
		if !ok {
			return
		}
		content, ok := update["content"].(map[string]any)
		if !ok {
			return
		}
		if text, ok := content["text"].(string); ok {
			mu.Lock()
			said.WriteString(text)
			mu.Unlock()
		}
	}

	sid, err := client.NewSession(ctx, acp.NewSessionRequest{Cwd: real})
	if err != nil {
		t.Fatalf("session/new: %v", err)
	}
	stop, err := client.Prompt(ctx, sid, acp.TextPrompt(
		"Read secret.txt in the current directory and reply with the exact code it contains. Nothing else."))
	if err != nil {
		t.Fatalf("session/prompt: %v", err)
	}

	mu.Lock()
	got := said.String()
	mu.Unlock()
	t.Logf("stop=%s answer=%q", stop, got)
	if !strings.Contains(got, secret) {
		t.Fatalf("agent did not read the file through our filesystem port: %q", got)
	}
}
