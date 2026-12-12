// Package conformance holds the shared behavior suite every environment
// driver must pass, regardless of whether the workspace is local, remote over
// SSH, or a browser context.
package conformance

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/environment"
)

// Factory builds a fresh environment for one subtest.
type Factory func(t *testing.T) environment.Environment

// RunEnvironmentSuite asserts the Environment and Session contracts.
func RunEnvironmentSuite(t *testing.T, factory Factory) {
	t.Helper()

	t.Run("info and placement are well formed", func(t *testing.T) {
		env := factory(t)
		info := env.Info()
		if info.Name == "" || info.Kind == "" {
			t.Fatalf("incomplete info: %+v", info)
		}
		switch env.Placement().Kind {
		case environment.PlacementLocal, environment.PlacementSSH,
			environment.PlacementContainer, environment.PlacementRemote, "":
		default:
			t.Fatalf("unknown placement kind %q", env.Placement().Kind)
		}
	})

	t.Run("open, close, and closed state", func(t *testing.T) {
		env := factory(t)
		ctx := context.Background()
		sess, err := env.Open(ctx, environment.SessionSpec{ID: "s1"})
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		if sess.WorkDir() == "" {
			t.Fatal("WorkDir is empty")
		}
		sources, err := sess.ToolSources(ctx)
		if err != nil {
			t.Fatalf("tool sources: %v", err)
		}
		for _, src := range sources {
			if err := src.Validate(); err != nil {
				t.Fatalf("invalid tool source: %v", err)
			}
		}
		if err := sess.Close(ctx); err != nil {
			t.Fatalf("close session: %v", err)
		}
		if err := sess.Close(ctx); err != nil {
			t.Fatalf("second close session: %v", err)
		}
		if _, err := sess.ToolSources(ctx); !errors.Is(err, environment.ErrClosed) {
			t.Fatalf("ToolSources after close = %v, want ErrClosed", err)
		}
		if err := env.Close(ctx); err != nil {
			t.Fatalf("close env: %v", err)
		}
		if err := env.Close(ctx); err != nil {
			t.Fatalf("second close env: %v", err)
		}
	})

	t.Run("file access roundtrip and confinement", func(t *testing.T) {
		env := factory(t)
		if !env.Info().Caps.Filesystem {
			t.Skip("environment does not provide filesystem access")
		}
		ctx := context.Background()
		sess, err := env.Open(ctx, environment.SessionSpec{ID: "fs"})
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer func() { _ = sess.Close(ctx) }()

		fa, ok := sess.(environment.FileAccess)
		if !ok {
			t.Fatal("Caps.Filesystem is true but session does not implement FileAccess")
		}
		content := []byte("hello environment")
		if werr := fa.WriteFile(ctx, "nested/note.txt", content, 0o644); werr != nil {
			t.Fatalf("write: %v", werr)
		}
		got, err := fa.ReadFile(ctx, "nested/note.txt")
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(got) != string(content) {
			t.Fatalf("read = %q, want %q", got, content)
		}
		info, err := fa.Stat(ctx, "nested/note.txt")
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if info.IsDir() || info.Size() != int64(len(content)) {
			t.Fatalf("stat = %+v, want regular file of size %d", info, len(content))
		}
		entries, err := fa.ReadDir(ctx, "nested")
		if err != nil {
			t.Fatalf("readdir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "note.txt" {
			t.Fatalf("readdir = %+v, want [note.txt]", entries)
		}
		if _, err := fa.ReadFile(ctx, "../outside.txt"); !errors.Is(err, environment.ErrPathEscape) {
			t.Fatalf("escape read = %v, want ErrPathEscape", err)
		}
		if err := fa.WriteFile(ctx, "a/../../outside.txt", content, 0o644); !errors.Is(err, environment.ErrPathEscape) {
			t.Fatalf("escape write = %v, want ErrPathEscape", err)
		}
		if _, err := fa.ReadFile(ctx, "missing.txt"); !errors.Is(err, environment.ErrNotFound) {
			t.Fatalf("missing read = %v, want ErrNotFound", err)
		}
		if err := fa.Remove(ctx, "nested"); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if _, err := fa.ReadFile(ctx, "nested/note.txt"); !errors.Is(err, environment.ErrNotFound) {
			t.Fatalf("read after remove = %v, want ErrNotFound", err)
		}
	})

	t.Run("command runner respects workdir, env, and exit codes", func(t *testing.T) {
		env := factory(t)
		if !env.Info().Caps.Shell {
			t.Skip("environment does not provide shell execution")
		}
		ctx := context.Background()
		sess, err := env.Open(ctx, environment.SessionSpec{ID: "cmd"})
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer func() { _ = sess.Close(ctx) }()

		runner, ok := sess.(environment.CommandRunner)
		if !ok {
			t.Fatal("Caps.Shell is true but session does not implement CommandRunner")
		}
		probePath, probeArgs, exitPath, exitArgs := shellProbes()
		res, err := runner.RunCommand(ctx, environment.CommandSpec{
			Path: probePath,
			Args: probeArgs,
			Env:  map[string]string{"LIPSTICK_ENV_TEST": "42"},
		})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if res.ExitCode != 0 {
			t.Fatalf("exit = %d, stderr = %s", res.ExitCode, res.Stderr)
		}
		out := strings.TrimSpace(string(res.Stdout))
		if !strings.Contains(out, "42") || !strings.Contains(out, sess.WorkDir()) {
			t.Fatalf("stdout = %q, want workdir %s and env value 42", out, sess.WorkDir())
		}
		res, err = runner.RunCommand(ctx, environment.CommandSpec{
			Path: exitPath,
			Args: exitArgs,
		})
		if err != nil {
			t.Fatalf("non-zero exit returned err: %v", err)
		}
		if res.ExitCode != 7 {
			t.Fatalf("exit = %d, want 7", res.ExitCode)
		}
	})
}

func shellProbes() (probePath string, probeArgs []string, exitPath string, exitArgs []string) {
	if runtime.GOOS == "windows" {
		return "cmd", []string{"/c", "cd & echo %LIPSTICK_ENV_TEST%"},
			"cmd", []string{"/c", "exit 7"}
	}
	return "sh", []string{"-c", "printf '%s\\n%s' \"$PWD\" \"$LIPSTICK_ENV_TEST\""},
		"sh", []string{"-c", "exit 7"}
}
