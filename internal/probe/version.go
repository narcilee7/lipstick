// Package probe asks an installed engine binary what it is.
//
// Capability sets must describe the engine that is actually running, not the
// one this driver was written against. No harness exposes a complete feature
// negotiation, but every one of them answers `--version`, which is enough to
// report the real version in system_init and to stop pretending the pinned
// version is the running version.
package probe

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// DefaultTimeout bounds the probe: a harness that hangs on --version must not
// delay a run.
const DefaultTimeout = 5 * time.Second

// EngineVersion runs `<binary> --version` and returns the first non-empty line,
// trimmed. Output may be on stderr (some CLIs do that), so both streams are
// read.
func EngineVersion(ctx context.Context, binary string) (string, error) {
	if strings.TrimSpace(binary) == "" {
		return "", fmt.Errorf("probe: binary is required")
	}
	ctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()

	out, err := exec.CommandContext(ctx, binary, "--version").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("probe: %s --version: %w", binary, err)
	}
	return firstLine(string(out)), nil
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
