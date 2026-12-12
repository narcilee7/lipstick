package pipeline

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/process"
	"github.com/lipstick-dev/lipstick/sandbox"
)

// The wrapper must actually confine the process, not just be plumbed through.
// workspace-write allows a write inside the workspace; read-only denies it.
func TestSandboxWrapperEnforcesFilesystem(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()

	def := agent.Definition{Harness: "sh", Sandbox: &sandbox.Policy{
		Filesystem:  sandbox.FilesystemWorkspaceWrite,
		Network:     sandbox.NetworkOff,
		Enforcement: sandbox.EnforcementHost,
	}}
	setup, err := resolveSandbox(ctx, def, workspace, "sh")
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("host sandbox unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	wrap := setup.wrap

	run := func(w harness.ProcessWrapper) (string, error) {
		p, err := process.Start(process.Spec{
			Path: "sh",
			Args: []string{"-c", "echo hi > inside.txt && cat inside.txt"},
			Dir:  workspace,
			Wrap: process.Wrapper(w),
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = p.Stdin().Close()
		out, _ := io.ReadAll(p.Stdout())
		err = p.Wait()
		return string(out), err
	}

	out, err := run(wrap)
	if err != nil {
		t.Fatalf("workspace-write run failed: %v", err)
	}
	if strings.TrimSpace(out) != "hi" {
		t.Fatalf("stdout = %q", out)
	}
	if _, err := os.Stat(filepath.Join(workspace, "inside.txt")); err != nil {
		t.Fatalf("workspace write did not land: %v", err)
	}

	// Read-only must refuse the same write. The exact exit path differs per
	// platform, so assert on the outcome that matters: no file.
	_ = os.Remove(filepath.Join(workspace, "inside.txt"))
	readonly := agent.Definition{Harness: "sh", Sandbox: &sandbox.Policy{
		Filesystem:  sandbox.FilesystemReadOnly,
		Network:     sandbox.NetworkOff,
		Enforcement: sandbox.EnforcementHost,
	}}
	setup2, err := resolveSandbox(ctx, readonly, workspace, "sh")
	if err != nil {
		t.Fatal(err)
	}
	defer setup2.Close()
	if _, err := run(setup2.wrap); err == nil {
		t.Fatal("read-only sandbox let a write succeed")
	}
	if _, err := os.Stat(filepath.Join(workspace, "inside.txt")); !os.IsNotExist(err) {
		t.Fatalf("read-only sandbox allowed a workspace write: %v", err)
	}
}

// An absent sandbox block means "engine default", not "silently read-only".
func TestNoSandboxPolicyMeansNoWrapper(t *testing.T) {
	setup, err := resolveSandbox(context.Background(), agent.Definition{Harness: "fake"}, t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if setup.wrap != nil || setup.engine != nil {
		t.Fatal("a definition without a sandbox block got an enforcement")
	}
}

// Refusing to run unenforced is the contract: silently dropping isolation is
// the capability lie ADR-0010 forbids.
func TestUnwiredEnforcementIsAnError(t *testing.T) {
	def := agent.Definition{Harness: "pi", Sandbox: &sandbox.Policy{
		Filesystem:  sandbox.FilesystemReadOnly,
		Network:     sandbox.NetworkOff,
		Enforcement: sandbox.EnforcementHarness,
	}}
	_, err := resolveSandbox(context.Background(), def, t.TempDir(), "pi")
	if err == nil || !strings.Contains(err.Error(), "not wired") {
		t.Fatalf("err = %v", err)
	}
}

// Codex takes the policy natively: no process wrap, just the translated
// sandboxPolicy for turn/start.
func TestCodexHarnessEnforcementTranslatesPolicy(t *testing.T) {
	workspace := t.TempDir()
	def := agent.Definition{Harness: "codex", Sandbox: &sandbox.Policy{
		Filesystem:  sandbox.FilesystemWorkspaceWrite,
		Network:     sandbox.NetworkOff,
		Enforcement: sandbox.EnforcementHarness,
	}}
	setup, err := resolveSandbox(context.Background(), def, workspace, "codex")
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if setup.wrap != nil {
		t.Fatal("codex harness enforcement wrapped the process as well")
	}
	if setup.engine["type"] != "workspaceWrite" || setup.engine["networkAccess"] != false {
		t.Fatalf("engine policy = %+v", setup.engine)
	}
	if !strings.Contains(setup.notice, "codex sandboxPolicy") {
		t.Fatalf("notice = %q", setup.notice)
	}
}

// A dimension Codex cannot express stops the run instead of being dropped.
func TestCodexHarnessEnforcementRefusesAllowlist(t *testing.T) {
	def := agent.Definition{Harness: "codex", Sandbox: &sandbox.Policy{
		Filesystem:  sandbox.FilesystemWorkspaceWrite,
		Network:     sandbox.NetworkAllowlist,
		Allowlist:   []string{"api.example.com"},
		Enforcement: sandbox.EnforcementHarness,
	}}
	_, err := resolveSandbox(context.Background(), def, t.TempDir(), "codex")
	if !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

// The container backend is reachable from the product, with the same refusal
// semantics when the runtime is missing.
func TestContainerEnforcementProducesWrapper(t *testing.T) {
	def := agent.Definition{Harness: "sh", Sandbox: &sandbox.Policy{
		Filesystem:  sandbox.FilesystemWorkspaceWrite,
		Network:     sandbox.NetworkOff,
		Enforcement: sandbox.EnforcementContainer,
		Image:       "curlimages/curl:8.10.1",
	}}
	setup, err := resolveSandbox(context.Background(), def, t.TempDir(), "sh")
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("container runtime unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if setup.wrap == nil {
		t.Fatal("container enforcement produced no wrapper")
	}
	if !strings.Contains(setup.notice, "enforced by container") {
		t.Fatalf("notice = %q", setup.notice)
	}
}

// A container without an explicit image would run the harness from a root
// filesystem that does not contain it; fail at startup instead.
func TestContainerEnforcementRequiresImage(t *testing.T) {
	t.Setenv("LIPSTICK_SANDBOX_IMAGE", "")
	def := agent.Definition{Harness: "claude", Sandbox: &sandbox.Policy{
		Filesystem:  sandbox.FilesystemWorkspaceWrite,
		Network:     sandbox.NetworkOff,
		Enforcement: sandbox.EnforcementContainer,
	}}
	_, err := resolveSandbox(context.Background(), def, t.TempDir(), "claude")
	if err == nil || !strings.Contains(err.Error(), "requires sandbox.image") {
		t.Fatalf("err = %v", err)
	}
}
