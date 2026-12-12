//go:build linux

package host_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/lipstick-dev/lipstick/sandbox"
	"github.com/lipstick-dev/lipstick/sandbox/host"
)

func TestBwrapArgs(t *testing.T) {
	ws := t.TempDir()
	p := sandbox.Policy{Filesystem: sandbox.FilesystemWorkspaceWrite, Network: sandbox.NetworkOff}
	args, err := host.BuildBwrapArgs(p, ws, true)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "--unshare-net") || !slices.Contains(args, "--die-with-parent") {
		t.Fatalf("bwrap args missing isolation flags: %v", args)
	}
}

func TestBwrapRejectsDomainAllowlist(t *testing.T) {
	p := sandbox.Policy{
		Filesystem: sandbox.FilesystemWorkspaceWrite,
		Network:    sandbox.NetworkAllowlist,
		Allowlist:  []string{"example.com"},
	}
	if _, err := host.BuildBwrapArgs(p, t.TempDir(), true); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}
