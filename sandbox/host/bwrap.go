//go:build linux

package host

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/lipstick-dev/lipstick/sandbox"
	"github.com/lipstick-dev/lipstick/sandbox/egress"
)

type bwrapPlatform struct {
	opts   Options
	binary string
	wsl    bool
}

func newPlatform(opts Options) (platform, error) {
	bin := opts.Binary
	if bin == "" {
		bin = "bwrap"
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("%w: %s not found on this host (install bubblewrap, or use a container backend)", sandbox.ErrUnavailable, bin)
	}
	return &bwrapPlatform{opts: opts, binary: resolved, wsl: isWSL()}, nil
}

func (p *bwrapPlatform) info() sandbox.BackendInfo {
	name := p.opts.Name
	if name == "" {
		name = "bwrap"
		if p.wsl {
			name = "bwrap-wsl2"
		}
	}
	return sandbox.BackendInfo{
		Name:        name,
		Enforcement: sandbox.EnforcementHost,
		Version:     "1",
		Caps: sandbox.Capabilities{
			ReadOnlyFS:     true,
			WorkspaceWrite: true,
			FullAccess:     true,
			NetworkOff:     true,
			// Domain allowlists are applied by the egress proxy wrap starts.
			// The flag stays false: bubblewrap cannot stop a process from
			// ignoring that proxy.
			NetworkAllowlist: false,
		},
	}
}

func (p *bwrapPlatform) wrap(policy sandbox.Policy, workDir string, cmd sandbox.Command) (*sandbox.Wrapped, error) {
	cleanup := func() {}
	env := append([]string{}, cmd.Env...)
	if policy.Network == sandbox.NetworkAllowlist {
		proxy, err := egress.Start("127.0.0.1:0", policy.Allowlist)
		if err != nil {
			return nil, err
		}
		cleanup = func() { _ = proxy.Close() }
		env = append(env, proxy.Env()...)
		// bubblewrap has no per-host filter. The process is given the
		// proxy and a shared network; the proxy refuses other hosts.
		policy.Network = sandbox.NetworkOn
		policy.Allowlist = nil
	}
	args, err := BuildBwrapArgs(policy, workDir, !p.opts.NoTemp)
	if err != nil {
		cleanup()
		return nil, err
	}
	args = append(args, "--", cmd.Path)
	args = append(args, cmd.Args...)
	out := exec.Command(p.binary, args...)
	out.Dir = cmd.Dir
	out.Env = env
	out.Stdin = cmd.Stdin
	out.Stdout = cmd.Stdout
	out.Stderr = cmd.Stderr
	return &sandbox.Wrapped{Cmd: out, Cleanup: cleanup}, nil
}

func isWSL() bool {
	if os.Getenv("WSL_DISTRO_NAME") != "" || os.Getenv("WSL_INTEROP") != "" {
		return true
	}
	data, err := os.ReadFile("/proc/sys/kernel/osrelease")
	return err == nil && strings.Contains(strings.ToLower(string(data)), "microsoft")
}

func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// BuildBwrapArgs builds the bubblewrap argv for policy.
//
// Bubblewrap isolates namespaces and bind mounts, not L7 domains: network
// allowlists require an external proxy, so only NetworkOff and NetworkOn are
// enforceable here.
func BuildBwrapArgs(policy sandbox.Policy, workDir string, allowTemp bool) ([]string, error) {
	cp, err := policy.Canonical(workDir)
	if err != nil {
		return nil, err
	}
	if cp.Network == sandbox.NetworkAllowlist {
		return nil, fmt.Errorf("%w: bubblewrap cannot filter domain allowlists without a network proxy", sandbox.ErrUnsupported)
	}

	args := []string{"--die-with-parent", "--new-session"}
	switch cp.Filesystem {
	case sandbox.FilesystemFullAccess:
		args = append(args, "--bind", "/", "/")
	case sandbox.FilesystemReadOnly:
		args = append(args, "--ro-bind", "/", "/")
	case sandbox.FilesystemWorkspaceWrite:
		args = append(args, "--ro-bind", "/", "/")
		roots, err := cp.WritableRoots(workDir)
		if err != nil {
			return nil, err
		}
		for _, r := range roots {
			args = append(args, "--bind", r, r)
		}
		for _, r := range cp.ReadOnlyPaths {
			if fileExists(r) {
				args = append(args, "--ro-bind", r, r)
			}
		}
	}
	args = append(args, "--dev", "/dev")
	if allowTemp {
		args = append(args, "--tmpfs", "/tmp")
	}
	if cp.Network == sandbox.NetworkOff {
		args = append(args, "--unshare-net")
	}
	return args, nil
}
