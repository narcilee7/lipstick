package main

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
	wrap, closeSandbox, err := resolveSandbox(ctx, def, workspace, io.Discard)
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("host sandbox unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer closeSandbox()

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
	wrap2, close2, err := resolveSandbox(ctx, readonly, workspace, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer close2()
	if _, err := run(wrap2); err == nil {
		t.Fatal("read-only sandbox let a write succeed")
	}
	if _, err := os.Stat(filepath.Join(workspace, "inside.txt")); !os.IsNotExist(err) {
		t.Fatalf("read-only sandbox allowed a workspace write: %v", err)
	}
}

// An absent sandbox block means "engine default", not "silently read-only".
func TestNoSandboxPolicyMeansNoWrapper(t *testing.T) {
	wrap, closeFn, err := resolveSandbox(context.Background(), agent.Definition{Harness: "fake"}, t.TempDir(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	if wrap != nil {
		t.Fatal("a definition without a sandbox block got a wrapper")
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
	_, _, err := resolveSandbox(context.Background(), def, t.TempDir(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "not wired") {
		t.Fatalf("err = %v", err)
	}
}
