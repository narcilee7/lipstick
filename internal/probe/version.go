// Package probe asks an installed engine binary what it is.
//
// Capability sets must describe the engine that is actually running, not the
// one this driver was written against. No harness exposes a complete feature
// negotiation, but every one of them answers `--version`, which is enough to
// report the real version in system_init and to stop pretending the pinned
// version is the running version.
package probe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// DefaultTimeout bounds the probe: a harness that hangs on --version must not
// delay a run.
//
// It is deliberately generous. Five seconds was measured on an idle laptop and
// turned into a flaky test the moment the machine was running three engines at
// once: a cold binary on a network home directory is slow for reasons that have
// nothing to do with the harness being broken. A slow start is recoverable; a
// false "your engine is broken" is not.
const DefaultTimeout = 15 * time.Second

// TimeoutEnv overrides DefaultTimeout, for CI machines that are slower still.
const TimeoutEnv = "LIPSTICK_PROBE_TIMEOUT"

// EngineVersion runs `<binary> --version` and returns the first non-empty line,
// trimmed. Output may be on stderr (some CLIs do that), so both streams are
// read.
func EngineVersion(ctx context.Context, binary string) (string, error) {
	return EngineVersionTimeout(ctx, binary, Timeout())
}

// Timeout is the bound EngineVersion applies when the caller sets no deadline.
func Timeout() time.Duration {
	if raw := strings.TrimSpace(os.Getenv(TimeoutEnv)); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return DefaultTimeout
}

// EngineVersionTimeout is EngineVersion with an explicit bound.
//
// The caller's deadline wins when it has one: a ctx bounded at 200ms means the
// caller wants to know within 200ms, and quietly extending it would be a
// different promise than the one they made. Otherwise the configured bound
// applies.
func EngineVersionTimeout(ctx context.Context, binary string, timeout time.Duration) (string, error) {
	if strings.TrimSpace(binary) == "" {
		return "", fmt.Errorf("probe: binary is required")
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	// bound is what the caller will actually experience: their own deadline
	// when they set one, otherwise the configured limit. It is printed in the
	// timeout error so the message names the number that ran out.
	bound := timeout
	if deadline, ok := ctx.Deadline(); ok {
		if left := time.Until(deadline); left > 0 {
			bound = left
		} else {
			bound = time.Millisecond
		}
	} else {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	cmd := exec.Command(binary, "--version")
	// Own process group: the deadline has to reach whatever the engine spawned,
	// or "bounded" means "bounded except for grandchildren" (see group_unix.go).
	isolate(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("probe: %s --version: %w", binary, err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		if err != nil {
			return "", fmt.Errorf("probe: %s --version: %w", binary, err)
		}
		return firstLine(out.String()), nil

	case <-ctx.Done():
		_ = killGroup(cmd)
		waitErr := <-done // reap; the group kill has closed the pipes
		_ = waitErr       // the context error below is the actionable one
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			// Say which bound ran out: "signal: killed" sends the reader
			// looking at the engine instead of at the clock.
			return "", fmt.Errorf("probe: %s --version: no answer within %s (raise %s if this machine is slow): %w",
				binary, bound.Round(time.Millisecond), TimeoutEnv, ctx.Err())
		}
		return "", fmt.Errorf("probe: %s --version: %w", binary, ctx.Err())
	}
}

// firstLine returns the first non-empty trimmed line.
func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}
