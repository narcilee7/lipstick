package compose

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/sandbox"
)

func TestResolvePlacement(t *testing.T) {
	local, err := resolvePlacement(agent.Definition{})
	if err != nil || local.kind != agent.PlacementLocal {
		t.Fatalf("default = %+v, %v", local, err)
	}

	def := agent.Definition{Environments: []agent.Environment{
		{Kind: agent.EnvBrowser, Name: "web", Placement: agent.PlacementContainer, Image: "agent:1"},
	}}
	got, err := resolvePlacement(def)
	if err != nil || got.kind != agent.PlacementContainer || got.image != "agent:1" {
		t.Fatalf("container = %+v, %v", got, err)
	}

	def.Environments = append(def.Environments, agent.Environment{Kind: agent.EnvMCP, Name: "m", Placement: agent.PlacementContainer, Image: "other:1"})
	if _, err := resolvePlacement(def); err == nil {
		t.Fatal("conflicting images accepted")
	}

	def = agent.Definition{Environments: []agent.Environment{
		{Kind: agent.EnvSSH, Name: "prod", Placement: agent.PlacementSSH},
	}}
	if _, err := resolvePlacement(def); err == nil {
		t.Fatal("ssh placement accepted although unimplemented")
	}

	// Container placement without any image is refused at resolution time.
	t.Setenv("LIPSTICK_SANDBOX_IMAGE", "")
	def = agent.Definition{Environments: []agent.Environment{
		{Kind: agent.EnvBrowser, Name: "web", Placement: agent.PlacementContainer},
	}}
	if _, err := resolvePlacement(def); err == nil {
		t.Fatal("container placement without image accepted")
	}
}

func TestPlacementConflictsWithHostSandbox(t *testing.T) {
	def := agent.Definition{Environments: []agent.Environment{
		{Kind: agent.EnvBrowser, Name: "web", Placement: agent.PlacementContainer, Image: "agent:1"},
	}}
	hostSetup := sandboxSetup{kind: "host", close: func() {}}
	if _, err := applyPlacement(context.Background(), hostSetup, def, t.TempDir(), remoteOptions{}); err == nil {
		t.Fatal("container placement nested inside host enforcement accepted")
	}
}

// A container placement with no sandbox block is itself the isolation.
func TestPlacementContainerBuildsWrapper(t *testing.T) {
	def := agent.Definition{Environments: []agent.Environment{
		{Kind: agent.EnvBrowser, Name: "web", Placement: agent.PlacementContainer, Image: "curlimages/curl:8.10.1"},
	}}
	setup, err := applyPlacement(context.Background(), sandboxSetup{close: func() {}}, def, t.TempDir(), remoteOptions{})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("container runtime unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if setup.wrap == nil || setup.kind != "container" {
		t.Fatalf("setup = %+v", setup)
	}
	if !strings.Contains(setup.notice, "harness placement: container") {
		t.Fatalf("notice = %q", setup.notice)
	}
}

func sshDef() agent.Definition {
	return agent.Definition{
		Name:    "remote",
		Harness: "claude",
		Environments: []agent.Environment{{
			Kind: agent.EnvSSH, Name: "prod", Placement: agent.PlacementSSH,
			SSH: &agent.SSHEnvironment{Addr: "bastion:22", User: "deploy", KeyFile: "/keys/id", Root: "/srv/app"},
		}},
	}
}

func TestSSHPlacementRewritesHarnessToSSH(t *testing.T) {
	decision, err := resolvePlacement(sshDef())
	if err != nil {
		t.Fatal(err)
	}
	if decision.kind != agent.PlacementSSH || decision.ssh == nil || decision.ssh.Addr != "bastion:22" {
		t.Fatalf("decision = %+v", decision)
	}

	setup, err := applyPlacement(context.Background(), sandboxSetup{kind: "harness", close: func() {}}, sshDef(), "/local/ws", remoteOptions{TunnelPort: 7777, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if !setup.remote || setup.kind != "ssh" || setup.wrap == nil {
		t.Fatalf("setup = %+v", setup)
	}

	inner := exec.Command("/opt/homebrew/bin/claude", "--output-format", "stream-json")
	inner.Env = []string{"A=B"}
	cmd, cleanup, err := setup.wrap(inner)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	joined := strings.Join(cmd.Args, " ")
	for _, want := range []string{
		"ssh", "-R", "127.0.0.1:7777:127.0.0.1:7777", "deploy@bastion:22",
		"cd '/srv/app'", "env A='B' LIPSTICK_MCP_TOKEN='t'",
		"claude '--output-format' 'stream-json'",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("ssh argv missing %q: %s", want, joined)
		}
	}
}

func TestSSHPlacementConflictsWithHostSandbox(t *testing.T) {
	if _, err := applyPlacement(context.Background(), sandboxSetup{kind: "host", close: func() {}}, sshDef(), "/local", remoteOptions{}); err == nil {
		t.Fatal("host sandbox wrapped a remote harness")
	}
}

func TestSSHPlacementServesMCPOverHTTP(t *testing.T) {
	// Remote placement cannot use a local Unix socket, but it can carry a
	// loopback HTTP ingress through the ssh tunnel.
	dir := t.TempDir()
	content := "name: remote\nharness: claude\nenvironments:\n  - kind: ssh\n    name: prod\n    placement: ssh\n    ssh: {addr: 'bastion:22', user: deploy, key_file: /keys/id, root: /srv/app}\n"
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	prep, err := Prepare(Options{AgentDir: dir, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer prep.Close()
	if prep.Placement.kind != agent.PlacementSSH {
		t.Fatalf("prepared placement = %+v", prep.Placement)
	}
	if len(prep.MCPServers) != 1 || prep.MCPServers[0].URL == "" || prep.MCPToken == "" {
		t.Fatalf("remote mcp servers = %+v", prep.MCPServers)
	}
	if want := fmt.Sprintf("http://127.0.0.1:%d/mcp", prep.MCPPort); prep.MCPServers[0].URL != want {
		t.Fatalf("url = %q, want %q", prep.MCPServers[0].URL, want)
	}
}
