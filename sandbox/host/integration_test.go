//go:build darwin || linux

package host_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/filesystem"
	"github.com/lipstick-dev/lipstick/internal/process"
	"github.com/lipstick-dev/lipstick/sandbox"
	"github.com/lipstick-dev/lipstick/sandbox/host"
)

func TestEnvironmentWithHostSandbox(t *testing.T) {
	ctx := context.Background()
	env := filesystem.New(filesystem.Options{Root: t.TempDir()})
	defer func() { _ = env.Close(ctx) }()
	sess, err := env.Open(ctx, environment.SessionSpec{ID: "sb-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close(ctx) }()

	b, err := host.New(host.Options{})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("host sandbox unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close(ctx) }()

	w, err := b.Wrap(ctx, sandbox.Policy{
		Filesystem:  sandbox.FilesystemWorkspaceWrite,
		Network:     sandbox.NetworkOff,
		Enforcement: sandbox.EnforcementHost,
	}, sess.WorkDir(), sandbox.Command{
		Path: "sh",
		Args: []string{"-c", "echo hello > greeting.txt && cat greeting.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Cleanup()

	proc, err := process.StartCmd(w.Cmd)
	if err != nil {
		t.Fatal(err)
	}
	_ = proc.Stdin().Close()
	out, err := io.ReadAll(proc.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Wait(); err != nil {
		t.Fatalf("sandboxed process failed: %v (%s)", err, proc.StderrTail())
	}
	if string(out) != "hello\n" {
		t.Fatalf("stdout = %q, want hello\\n", out)
	}
	data, err := os.ReadFile(filepath.Join(sess.WorkDir(), "greeting.txt"))
	if err != nil || string(data) != "hello\n" {
		t.Fatalf("workspace file = %q, err=%v", data, err)
	}
}
