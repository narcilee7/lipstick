package probe

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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

// A caller with its own deadline gets its own deadline: extending it would be a
// different promise than the one they made.
func TestEngineVersionHonoursACallerDeadline(t *testing.T) {
	path := script(t, `sleep 5; echo late`)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := EngineVersion(ctx, path)
	if err == nil {
		t.Fatal("a probing call outlived its context")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("waited %s with a 150ms deadline", elapsed)
	}
	if !strings.Contains(err.Error(), "no answer within") {
		t.Fatalf("err = %v, want a timeout that says which bound ran out", err)
	}
}

// CI machines are slower than a laptop, so the bound is adjustable — and the
// error names the knob, because "signal: killed" sends the reader looking at
// the engine instead of at the clock.
func TestEngineVersionTimeoutIsConfigurable(t *testing.T) {
	t.Setenv(TimeoutEnv, "100ms")
	if got := Timeout(); got != 100*time.Millisecond {
		t.Fatalf("Timeout() = %s", got)
	}
	path := script(t, `sleep 5; echo late`)
	if _, err := EngineVersion(context.Background(), path); err == nil {
		t.Fatal("the configured bound was not applied")
	} else if !strings.Contains(err.Error(), TimeoutEnv) {
		t.Fatalf("err = %v, want it to name %s", err, TimeoutEnv)
	}

	// A nonsense value must not disable the bound.
	t.Setenv(TimeoutEnv, "not-a-duration")
	if got := Timeout(); got != DefaultTimeout {
		t.Fatalf("Timeout() with a bad override = %s, want the default", got)
	}
}

// The default is generous on purpose: five seconds was measured on an idle
// laptop and flaked under load. This is a regression guard, not a preference.
func TestDefaultTimeoutToleratesALoadedMachine(t *testing.T) {
	if DefaultTimeout < 10*time.Second {
		t.Fatalf("DefaultTimeout = %s; a loaded machine will flake", DefaultTimeout)
	}
}
