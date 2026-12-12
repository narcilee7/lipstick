package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func TestSecretsCommandRoundTrip(t *testing.T) {
	state := t.TempDir()
	if _, err := runCLI(t, "secrets", "set", "TOKEN", "--value", "s3cret", "--state", state); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "secrets", "set", "EMPTY", "--value", "", "--state", state); err == nil {
		t.Fatal("empty secret accepted")
	}

	out, err := runCLI(t, "secrets", "list", "--state", state)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "TOKEN") || strings.Contains(out, "s3cret") {
		t.Fatalf("list leaked or missed: %q", out)
	}

	path := filepath.Join(state, "credentials.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file mode = %o", info.Mode().Perm())
	}

	if _, err := runCLI(t, "secrets", "rm", "TOKEN", "--state", state); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "secrets", "list", "--state", state)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "TOKEN") {
		t.Fatalf("secret survived rm: %q", out)
	}
}

func TestSecretsCommandRegistered(t *testing.T) {
	if _, err := runCLI(t, "secrets", "--help"); err != nil {
		t.Fatalf("secrets command missing: %v", err)
	}
}
