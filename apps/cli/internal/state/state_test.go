package state_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lipstick-dev/lipstick/apps/cli/internal/state"
)

func TestDirCreatesPrivateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "state")
	got, err := state.Dir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != dir {
		t.Fatalf("dir = %q", got)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
}

func TestDirEnvFallback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LIPSTICK_STATE", dir)
	got, err := state.Dir("")
	if err != nil {
		t.Fatal(err)
	}
	if got != dir {
		t.Fatalf("dir = %q, want %q", got, dir)
	}
}

func TestSanitizeCannotTraverse(t *testing.T) {
	cases := map[string]string{
		"..":           "agent",
		".":            "agent",
		"":             "agent",
		"a/b":          "a-b",
		"../../etc":    "..-..-etc", // separators become dashes: one safe segment
		"reviewer-1.0": "reviewer-1.0",
	}
	for in, want := range cases {
		if got := state.Sanitize(in); got != want {
			t.Errorf("Sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}
