package sandbox_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/lipstick-dev/lipstick/sandbox"
)

func TestTranslateCodex(t *testing.T) {
	ws, _ := filepath.EvalSymlinks(t.TempDir())
	p := sandbox.Policy{Filesystem: sandbox.FilesystemWorkspaceWrite, Network: sandbox.NetworkOff}
	cfg, err := sandbox.Translate("codex", p, ws)
	if err != nil {
		t.Fatal(err)
	}
	if cfg["type"] != "workspaceWrite" || cfg["networkAccess"] != false {
		t.Fatalf("codex cfg = %+v", cfg)
	}
	roots := cfg["writableRoots"].([]string)
	if len(roots) != 1 || roots[0] != ws {
		t.Fatalf("codex writable_roots = %v", roots)
	}

	cfg, err = sandbox.Translate("codex", sandbox.DefaultPolicy(), ws)
	if err != nil {
		t.Fatal(err)
	}
	if cfg["type"] != "readOnly" {
		t.Fatalf("default codex type = %v", cfg["type"])
	}

	// The app-server schema has no domain allowlist; downgrading it to "on"
	// would silently widen the policy.
	_, err = sandbox.Translate("codex", sandbox.Policy{
		Filesystem: sandbox.FilesystemWorkspaceWrite,
		Network:    sandbox.NetworkAllowlist,
		Allowlist:  []string{"api.example.com"},
	}, ws)
	if !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("allowlist err = %v, want ErrUnsupported", err)
	}
}

func TestTranslateClaude(t *testing.T) {
	ws, _ := filepath.EvalSymlinks(t.TempDir())
	p := sandbox.Policy{
		Filesystem: sandbox.FilesystemWorkspaceWrite,
		Network:    sandbox.NetworkAllowlist,
		Allowlist:  []string{"api.anthropic.com"},
	}
	cfg, err := sandbox.Translate("claude", p, ws)
	if err != nil {
		t.Fatal(err)
	}
	s := cfg["sandbox"].(map[string]any)
	if s["enabled"] != true {
		t.Fatalf("claude sandbox not enabled: %+v", s)
	}
	fsCfg := s["filesystem"].(map[string]any)
	writes := fsCfg["allowWrite"].([]string)
	if len(writes) != 1 || writes[0] != ws {
		t.Fatalf("claude allowWrite = %v", writes)
	}
	deny := fsCfg["denyWrite"].([]string)
	foundGit := false
	for _, d := range deny {
		if d == filepath.Join(ws, ".git") {
			foundGit = true
		}
	}
	if !foundGit {
		t.Fatalf("claude denyWrite missing .git: %v", deny)
	}
	netCfg := s["network"].(map[string]any)
	if netCfg["allowedDomains"].([]string)[0] != "api.anthropic.com" {
		t.Fatalf("claude network = %+v", netCfg)
	}
}
