package sandbox_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/lipstick-dev/lipstick/sandbox"
)

func TestPolicyValidation(t *testing.T) {
	cases := []struct {
		name string
		p    sandbox.Policy
		ok   bool
	}{
		{"default", sandbox.DefaultPolicy(), true},
		{"missing modes", sandbox.Policy{}, false},
		{"bad fs", sandbox.Policy{Filesystem: "rw", Network: sandbox.NetworkOff}, false},
		{"allowlist empty", sandbox.Policy{Filesystem: sandbox.FilesystemReadOnly, Network: sandbox.NetworkAllowlist}, false},
		{"allowlist ok", sandbox.Policy{Filesystem: sandbox.FilesystemWorkspaceWrite, Network: sandbox.NetworkAllowlist, Allowlist: []string{"example.com"}}, true},
		{"bad enforcement", sandbox.Policy{Filesystem: sandbox.FilesystemReadOnly, Network: sandbox.NetworkOff, Enforcement: "magic"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.p.Validate()
			if tc.ok && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.ok && !errors.Is(err, sandbox.ErrInvalidPolicy) {
				t.Fatalf("err = %v, want ErrInvalidPolicy", err)
			}
		})
	}
}

func TestCanonicalAndAmendment(t *testing.T) {
	ws, _ := filepath.EvalSymlinks(t.TempDir())
	p := sandbox.Policy{
		Filesystem:         sandbox.FilesystemWorkspaceWrite,
		Network:            sandbox.NetworkOff,
		ExtraWritablePaths: []string{"out", "out"},
	}
	roots, err := p.WritableRoots(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 2 || roots[0] != ws || roots[1] != filepath.Join(ws, "out") {
		t.Fatalf("roots = %v", roots)
	}

	patched := p.Apply(sandbox.Amendment{
		AddWritablePaths: []string{"shared"},
		AddNetworkAllow:  []string{"api.example.com"},
	})
	if patched.Filesystem != sandbox.FilesystemWorkspaceWrite || patched.Network != sandbox.NetworkAllowlist {
		t.Fatalf("amendment escalated modes: %+v", patched)
	}
	roots, err = patched.WritableRoots(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 3 {
		t.Fatalf("roots after amendment = %v", roots)
	}
}
