package compose

// Harness placement: where the engine runs, decided from what the agent's world
// needs (ADR-0031). Only container is implemented; a request for remote (ssh)
// execution is refused rather than silently running the harness somewhere the
// world is not.

import (
	"context"
	"fmt"
	"os"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/sandbox"
	sandboxcontainer "github.com/lipstick-dev/lipstick/sandbox/container"
)

type placementDecision struct {
	kind  string
	image string
	ssh   *agent.SSHEnvironment
}

// resolvePlacement folds per-environment requests into one harness placement.
// Conflicting images are an error: a session has exactly one harness.
func resolvePlacement(def agent.Definition) (placementDecision, error) {
	out := placementDecision{kind: agent.PlacementLocal}
	for _, env := range def.Environments {
		switch env.Placement {
		case "", agent.PlacementLocal:
			continue
		case agent.PlacementSSH:
			if env.SSH == nil {
				return out, fmt.Errorf("environment %q: placement ssh needs an ssh block", env.Name)
			}
			if out.kind == agent.PlacementContainer {
				return out, fmt.Errorf("environment %q: ssh placement conflicts with container placement", env.Name)
			}
			out.kind = agent.PlacementSSH
			cfg := *env.SSH
			out.ssh = &cfg
		case agent.PlacementContainer:
			if out.kind == agent.PlacementContainer && out.image != "" && env.Image != "" && out.image != env.Image {
				return out, fmt.Errorf("environment %q: container image %q conflicts with %q", env.Name, env.Image, out.image)
			}
			out.kind = agent.PlacementContainer
			if env.Image != "" {
				out.image = env.Image
			}
		default:
			return out, fmt.Errorf("environment %q: unknown placement %q", env.Name, env.Placement)
		}
	}
	if out.kind == agent.PlacementContainer && out.image == "" {
		out.image = os.Getenv("LIPSTICK_SANDBOX_IMAGE")
	}
	if out.kind == agent.PlacementContainer && out.image == "" {
		return out, fmt.Errorf("harness placement container requires an image (environment image or $LIPSTICK_SANDBOX_IMAGE) containing the harness")
	}
	return out, nil
}

// remoteOptions carry the loopback MCP ingress to a remote engine: the port is
// forwarded back through ssh and the token guards the tunneled endpoint.
type remoteOptions struct {
	TunnelPort int
	Token      string
}

// applyPlacement turns the decision into a process wrapper, reusing the
// container sandbox backend (the harness is just another process inside it).
func applyPlacement(ctx context.Context, setup sandboxSetup, def agent.Definition, workspace string, remote remoteOptions) (sandboxSetup, error) {
	decision, err := resolvePlacement(def)
	if err != nil {
		return setup, err
	}
	if decision.kind == agent.PlacementSSH {
		if setup.kind == "host" || setup.kind == "container" {
			return setup, fmt.Errorf("sandbox enforcement %q conflicts with harness placement ssh: "+
				"a local sandbox cannot wrap a remote process", setup.kind)
		}
		wrap, err := sshWrapper(decision.ssh, decision.ssh.Root, remote)
		if err != nil {
			return setup, err
		}
		setup.wrap = wrap
		setup.kind = "ssh"
		setup.remote = true
		note := fmt.Sprintf("harness placement: ssh (%s@%s)", decision.ssh.User, decision.ssh.Addr)
		if setup.notice == "" {
			setup.notice = note
		} else {
			setup.notice += "; " + note
		}
		return setup, nil
	}
	if decision.kind != agent.PlacementContainer {
		return setup, nil
	}
	switch setup.kind {
	case "container":
		setup.notice += "; harness placement: container"
		return setup, nil
	case "":
		cs, err := containerSetup(ctx, decision.image, workspace)
		if err != nil {
			return setup, err
		}
		cs.notice += fmt.Sprintf("; harness placement: container (image %s)", decision.image)
		return cs, nil
	default:
		return setup, fmt.Errorf("sandbox enforcement %q conflicts with harness placement container: "+
			"a container placement is the harness process itself, not a nested wrapper", setup.kind)
	}
}

// containerSetup builds the container process wrapper shared by sandbox
// enforcement and placement.
func containerSetup(ctx context.Context, image, workspace string) (sandboxSetup, error) {
	if image == "" {
		return sandboxSetup{close: func() {}}, fmt.Errorf("sandbox: container enforcement requires sandbox.image " +
			"(an image containing the harness binary on PATH)")
	}
	backend, err := sandboxcontainer.New(sandboxcontainer.Options{Image: image})
	if err != nil {
		return sandboxSetup{close: func() {}}, fmt.Errorf("sandbox: container unavailable, refusing to run unenforced: %w", err)
	}
	policy := sandbox.Policy{
		Filesystem:  sandbox.FilesystemWorkspaceWrite,
		Network:     sandbox.NetworkOff,
		Enforcement: sandbox.EnforcementContainer,
	}
	if _, err := policy.Canonical(workspace); err != nil {
		_ = backend.Close(ctx)
		return sandboxSetup{close: func() {}}, fmt.Errorf("sandbox: %w", err)
	}
	info := backend.Info()
	notice := fmt.Sprintf("sandbox: workspace-write filesystem, off network, enforced by container (%s, image %s)",
		info.Name, image)
	return sandboxSetup{
		wrap:   byName(processWrapper(ctx, backend, policy, workspace)),
		notice: notice,
		kind:   "container",
		close:  func() { _ = backend.Close(context.Background()) },
	}, nil
}
