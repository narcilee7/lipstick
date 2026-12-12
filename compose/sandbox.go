package compose

// Sandbox wiring: the definition's policy becomes either a process wrapper
// (host OS primitives or a container runtime) or a harness-native policy
// (Codex turn/start). Policy and enforcement stay orthogonal (ADR-0009).
//
// Nothing here guesses an engine's schema: Codex's tagged enum comes from
// `codex app-server generate-json-schema`, and the container argv is verified
// against the shared backend conformance suite. An enforcement that is not
// wired is an error, never a silent downgrade.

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
	sandboxcontainer "github.com/lipstick-dev/lipstick/sandbox/container"
	sandboxhost "github.com/lipstick-dev/lipstick/sandbox/host"
)

// sandboxSetup is the resolved enforcement: exactly one of wrap/engine is set.
type sandboxSetup struct {
	wrap   harness.ProcessWrapper
	engine map[string]any // harness-native policy (Codex sandboxPolicy)
	notice string
	// kind is "host", "container", "harness", "ssh" or "" (none). Placement
	// has to know which one it is looking at.
	kind string
	// remote marks a harness that runs off-host: the tool plane's MCP ingress
	// is local-only and memory files cannot be materialized where it runs.
	remote bool
	close  func()
}

func (s sandboxSetup) Close() {
	if s.close != nil {
		s.close()
	}
}

// resolveSandbox returns the enforcement for the definition's policy. An absent
// sandbox block means "engine default", not "silently read-only".
func resolveSandbox(ctx context.Context, def agent.Definition, workspace, harnessName string) (sandboxSetup, error) {
	noop := sandboxSetup{close: func() {}}
	if def.Sandbox == nil {
		return noop, nil
	}
	policy := *def.Sandbox
	if policy.Enforcement == "" {
		policy.Enforcement = sandbox.EnforcementHost
	}

	switch policy.Enforcement {
	case sandbox.EnforcementHost:
		// A workspace inside the system temp directory would otherwise be
		// covered by the backend's temp-scratch allowance, silently turning a
		// read-only policy into a writable one.
		backend, err := sandboxhost.New(sandboxhost.Options{NoTemp: insideTempDir(workspace)})
		if err != nil {
			return noop, fmt.Errorf("sandbox: host enforcement unavailable, refusing to run unenforced: %w", err)
		}
		if _, err := policy.Canonical(workspace); err != nil {
			_ = backend.Close(ctx)
			return noop, fmt.Errorf("sandbox: %w", err)
		}
		notice := fmt.Sprintf("sandbox: %s filesystem, %s network, enforced by %s",
			policy.Filesystem, policy.Network, backend.Info().Name)
		return sandboxSetup{
			wrap:   processWrapper(ctx, backend, policy, workspace),
			notice: notice,
			kind:   "host",
			close:  func() { _ = backend.Close(context.Background()) },
		}, nil

	case sandbox.EnforcementContainer:
		// The harness must exist inside the image, and there is no sane default
		// image for that: an explicit image is required, and the harness is
		// addressed by name from the image PATH (the host path does not exist
		// in a container root filesystem).
		if policy.Image == "" && os.Getenv("LIPSTICK_SANDBOX_IMAGE") == "" {
			return noop, fmt.Errorf("sandbox: container enforcement requires sandbox.image "+
				"(an image containing the %q binary on PATH)", harnessName)
		}
		backend, err := sandboxcontainer.New(sandboxcontainer.Options{
			Image:      policy.Image,
			DockerHost: policy.DockerHost,
		})
		if err != nil {
			return noop, fmt.Errorf("sandbox: container enforcement unavailable, refusing to run unenforced: %w", err)
		}
		if _, err := policy.Canonical(workspace); err != nil {
			_ = backend.Close(ctx)
			return noop, fmt.Errorf("sandbox: %w", err)
		}
		info := backend.Info()
		notice := fmt.Sprintf("sandbox: %s filesystem, %s network, enforced by container (%s, image %s)",
			policy.Filesystem, policy.Network, info.Name, imageFor(policy))
		wrap := byName(processWrapper(ctx, backend, policy, workspace))
		return sandboxSetup{
			wrap:   wrap,
			notice: notice,
			kind:   "container",
			close:  func() { _ = backend.Close(context.Background()) },
		}, nil

	case sandbox.EnforcementHarness:
		if harnessName != "codex" {
			return noop, fmt.Errorf("sandbox: harness-native enforcement is not wired for %q yet; use host or container", harnessName)
		}
		cfg, err := sandbox.TranslateCodex(policy, workspace)
		if err != nil {
			// Unsupported dimensions (domain allowlists) must stop the run,
			// not be dropped: the definition asked for them.
			return noop, fmt.Errorf("sandbox: %w", err)
		}
		notice := fmt.Sprintf("sandbox: %s filesystem, %s network, enforced by codex sandboxPolicy",
			policy.Filesystem, policy.Network)
		return sandboxSetup{engine: cfg, notice: notice, kind: "harness", close: func() {}}, nil

	default:
		return noop, fmt.Errorf("sandbox: enforcement %q is not available in this build", policy.Enforcement)
	}
}

// processWrapper adapts a backend to the harness process hook.
func processWrapper(ctx context.Context, backend sandbox.Backend, policy sandbox.Policy, workspace string) harness.ProcessWrapper {
	return func(cmd *exec.Cmd) (*exec.Cmd, func(), error) {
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
}

// byName makes a wrapped command refer to the harness by name, so the image's
// PATH resolves it. The host binary path (e.g. /opt/homebrew/bin/claude) does
// not exist inside a container filesystem.
func byName(inner harness.ProcessWrapper) harness.ProcessWrapper {
	return func(cmd *exec.Cmd) (*exec.Cmd, func(), error) {
		name := filepath.Base(cmd.Path)
		cmd.Path = name
		if len(cmd.Args) > 0 {
			cmd.Args[0] = name
		}
		return inner(cmd)
	}
}

func imageFor(policy sandbox.Policy) string {
	if policy.Image != "" {
		return policy.Image
	}
	if image := os.Getenv("LIPSTICK_SANDBOX_IMAGE"); image != "" {
		return image
	}
	return "debian:stable-slim"
}

// insideTempDir reports whether path is inside the system temp directory.
// Symlinks are resolved first: on macOS /var is /private/var.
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
