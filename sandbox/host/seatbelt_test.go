//go:build darwin

package host_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/sandbox"
	"github.com/lipstick-dev/lipstick/sandbox/host"
)

func TestSeatbeltProfile(t *testing.T) {
	ws := t.TempDir()
	p := sandbox.Policy{
		Filesystem: sandbox.FilesystemWorkspaceWrite,
		Network:    sandbox.NetworkOff,
	}
	profile, err := host.BuildSeatbeltProfile(p, ws, true)
	if err != nil {
		t.Fatal(err)
	}
	realWS, _ := filepath.EvalSymlinks(ws)
	if !strings.Contains(profile, `(subpath "`+realWS+`")`) {
		t.Fatalf("profile missing canonical workspace:\n%s", profile)
	}
	if !strings.Contains(profile, `(deny network*)`) {
		t.Fatalf("profile missing network deny:\n%s", profile)
	}
	if !strings.Contains(profile, `(subpath "`+filepath.Join(realWS, ".git")+`")`) {
		t.Fatalf("profile missing .git protection:\n%s", profile)
	}
}

func TestSeatbeltRejectsRemoteDomainWithoutProxy(t *testing.T) {
	p := sandbox.Policy{
		Filesystem: sandbox.FilesystemReadOnly,
		Network:    sandbox.NetworkAllowlist,
		Allowlist:  []string{"example.com:443"},
	}
	_, err := host.BuildSeatbeltProfile(p, t.TempDir(), false)
	if !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

func TestSeatbeltDomainGoesThroughTheProxy(t *testing.T) {
	b, err := host.New(host.Options{})
	if err != nil {
		t.Skip(err)
	}
	wrapped, err := b.Wrap(context.Background(), sandbox.Policy{
		Filesystem: sandbox.FilesystemReadOnly,
		Network:    sandbox.NetworkAllowlist,
		Allowlist:  []string{"example.com:443"},
	}, t.TempDir(), sandbox.Command{Path: "true"})
	if err != nil {
		t.Fatal(err)
	}
	defer wrapped.Cleanup()
	joined := strings.Join(wrapped.Cmd.Args, "\n")
	if strings.Contains(joined, "example.com") || !strings.Contains(joined, "localhost:") {
		t.Fatalf("profile still names the domain or missed the proxy:\n%s", joined)
	}
	env := strings.Join(wrapped.Cmd.Env, "\n")
	if !strings.Contains(env, "http_proxy=http://127.0.0.1:") {
		t.Fatalf("env = %s", env)
	}
}
