package filesystem_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/conformance"
	"github.com/lipstick-dev/lipstick/environment/filesystem"
)

func TestFilesystemConformance(t *testing.T) {
	conformance.RunEnvironmentSuite(t, func(t *testing.T) environment.Environment {
		return filesystem.New(filesystem.Options{Root: t.TempDir()})
	})
}

func TestIsolateSessions(t *testing.T) {
	root := t.TempDir()
	env := filesystem.New(filesystem.Options{Root: root, IsolateSessions: true})
	defer func() { _ = env.Close(context.Background()) }()
	ctx := context.Background()

	s1, err := env.Open(ctx, environment.SessionSpec{ID: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := env.Open(ctx, environment.SessionSpec{ID: "beta"})
	if err != nil {
		t.Fatal(err)
	}
	if s1.WorkDir() == s2.WorkDir() {
		t.Fatalf("expected isolated workdirs, both %q", s1.WorkDir())
	}
	fa := s1.(environment.FileAccess)
	if err := fa.WriteFile(ctx, "a.txt", []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s2.WorkDir(), "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("session beta saw alpha's file: %v", err)
	}
}

func TestNativeToolsAndBinding(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	env := filesystem.New(filesystem.Options{Root: root, ToolPrefix: "ws"})
	defer func() { _ = env.Close(ctx) }()
	sess, err := env.Open(ctx, environment.SessionSpec{ID: "bind"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close(ctx) }()

	reg := capability.NewRegistry()
	binding, err := environment.BindTools(ctx, sess, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = binding.Close() }()

	for _, name := range []string{"ws__fs_write", "ws__fs_read", "ws__fs_list", "ws__fs_search"} {
		if _, ok := reg.Get(name); !ok {
			t.Fatalf("missing tool %s", name)
		}
	}

	res, err := reg.Call(ctx, "ws__fs_write", json.RawMessage(`{"path":"docs/a.md","content":"hello"}`))
	if err != nil || res.IsError {
		t.Fatalf("write tool: res=%+v err=%v", res, err)
	}
	res, err = reg.Call(ctx, "ws__fs_read", json.RawMessage(`{"path":"docs/a.md"}`))
	if err != nil || res.IsError || res.Content[0].Text != "hello" {
		t.Fatalf("read tool: res=%+v err=%v", res, err)
	}
	res, err = reg.Call(ctx, "ws__fs_search", json.RawMessage(`{"query":"a.md"}`))
	if err != nil || !strings.Contains(res.Content[0].Text, filepath.Join("docs", "a.md")) {
		t.Fatalf("search tool: res=%+v err=%v", res, err)
	}
	res, err = reg.Call(ctx, "ws__fs_read", json.RawMessage(`{"path":"../escape"}`))
	if err != nil || !res.IsError {
		t.Fatalf("escape should be a tool error, got %+v err=%v", res, err)
	}

	if err := binding.Close(); err != nil {
		t.Fatal(err)
	}
	if reg.Len() != 0 {
		t.Fatalf("registry has %d tools after binding close", reg.Len())
	}
}

func TestReadOnly(t *testing.T) {
	ctx := context.Background()
	env := filesystem.New(filesystem.Options{Root: t.TempDir(), ReadOnly: true})
	defer func() { _ = env.Close(ctx) }()
	sess, err := env.Open(ctx, environment.SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	reg := capability.NewRegistry()
	if _, err := sess.(environment.ToolRegistrar).RegisterTools(ctx, reg); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("fs_write"); ok {
		t.Fatal("read-only workspace registered fs_write")
	}
}
