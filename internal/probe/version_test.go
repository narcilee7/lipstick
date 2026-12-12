package probe

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func script(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script probe is unix-only")
	}
	path := filepath.Join(t.TempDir(), "engine")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEngineVersionReadsSelfReportedVersion(t *testing.T) {
	path := script(t, `echo "pi 1.2.3"`)
	v, err := EngineVersion(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if v != "pi 1.2.3" {
		t.Fatalf("version = %q", v)
	}
}

func TestEngineVersionTakesFirstNonEmptyLine(t *testing.T) {
	path := script(t, `echo ""; echo "  2.0.0-beta.1  "; echo "build 42"`)
	v, err := EngineVersion(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if v != "2.0.0-beta.1" {
		t.Fatalf("version = %q", v)
	}
}

func TestEngineVersionFailureIsReported(t *testing.T) {
	path := script(t, `echo "no --version support" >&2; exit 2`)
	if _, err := EngineVersion(context.Background(), path); err == nil {
		t.Fatal("expected an error")
	}
}

func TestEngineVersionMissingBinary(t *testing.T) {
	if _, err := EngineVersion(context.Background(), filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := EngineVersion(context.Background(), ""); err == nil {
		t.Fatal("empty binary must be rejected")
	}
}
