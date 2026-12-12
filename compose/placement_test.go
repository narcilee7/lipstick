package compose

import (
	"context"
	"errors"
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
	if _, err := applyPlacement(context.Background(), hostSetup, def, t.TempDir()); err == nil {
		t.Fatal("container placement nested inside host enforcement accepted")
	}
}

// A container placement with no sandbox block is itself the isolation.
func TestPlacementContainerBuildsWrapper(t *testing.T) {
	def := agent.Definition{Environments: []agent.Environment{
		{Kind: agent.EnvBrowser, Name: "web", Placement: agent.PlacementContainer, Image: "curlimages/curl:8.10.1"},
	}}
	setup, err := applyPlacement(context.Background(), sandboxSetup{close: func() {}}, def, t.TempDir())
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
