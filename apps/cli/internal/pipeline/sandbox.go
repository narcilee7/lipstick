package pipeline

// Sandbox wiring: the definition's policy becomes a process wrapper around the
// harness. Policy and enforcement stay orthogonal (ADR-0009): this file only
// picks the enforcement layer and refuses to run unenforced when the definition
// asked for isolation.
//
// The harness-internal context (translating policy into an engine's own sandbox
// config) is deliberately not faked here. An engine that has not been verified
// against its native sandbox schema gets an explicit error instead of a silent
// downgrade.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/sandbox"
	sandboxhost "github.com/lipstick-dev/lipstick/sandbox/host"
)

// resolveSandbox returns the process wrapper for the definition's policy, a
// closer for the backend, and a human-readable notice. A nil wrapper with no
// notice means "run with the engine's own behavior", which is what an absent
// sandbox block asks for.
func resolveSandbox(ctx context.Context, def agent.Definition, workspace string) (harness.ProcessWrapper, func(), string, error) {
	if def.Sandbox == nil {
		return nil, func() {}, "", nil
	}
	policy := *def.Sandbox
	if policy.Enforcement == "" {
		policy.Enforcement = sandbox.EnforcementHost
	}

	switch policy.Enforcement {
	case sandbox.EnforcementHost:
		// A workspace inside the system temp directory would otherwise be
		// covered by the backend's temp-scratch allowance, silently turning a
		// read-only policy into a writable one. Disable temp writes in that
		// case so the policy means what it says.
		backend, err := sandboxhost.New(sandboxhost.Options{NoTemp: insideTempDir(workspace)})
		if err != nil {
			// Running without the requested isolation is worse than not
			// running: the definition says what the consequences may be.
			return nil, nil, "", fmt.Errorf("sandbox: host enforcement unavailable, refusing to run unenforced: %w", err)
		}
		// Catch contradictory or unresolvable policy before spawning.
		if _, err := policy.Canonical(workspace); err != nil {
			_ = backend.Close(ctx)
			return nil, nil, "", fmt.Errorf("sandbox: %w", err)
		}
		notice := fmt.Sprintf("sandbox: %s filesystem, %s network, enforced by %s",
			policy.Filesystem, policy.Network, backend.Info().Name)

		wrap := func(cmd *exec.Cmd) (*exec.Cmd, func(), error) {
			wrapped, err := backend.Wrap(ctx, policy, workspace, sandbox.Command{
				Path: cmd.Path,
				Args: cmd.Args[min(1, len(cmd.Args)):],
				Dir:  cmd.Dir,
				Env:  cmd.Env,
			})
			if err != nil {
				return nil, nil, err
			}
			return wrapped.Cmd, wrapped.Cleanup, nil
		}
		return wrap, func() { _ = backend.Close(context.Background()) }, notice, nil

	case sandbox.EnforcementHarness:
		return nil, nil, "", fmt.Errorf("sandbox: enforcement %q needs an engine-native translation, "+
			"which is not wired for %q yet; use enforcement: host", policy.Enforcement, def.Harness)
	default:
		return nil, nil, "", fmt.Errorf("sandbox: enforcement %q is not available in this build", policy.Enforcement)
	}
}

// insideTempDir reports whether path is inside the system temp directory.
// Symlinks are resolved first: on macOS /var is /private/var, and comparing the
// raw paths would miss every file under the user temp root.
func insideTempDir(path string) bool {
	tmp := os.TempDir()
	if resolved, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = resolved
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	rel, err := filepath.Rel(tmp, path)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
