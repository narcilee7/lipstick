//go:build darwin

package host_test

import (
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
