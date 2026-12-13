//go:build darwin

package host

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/lipstick-dev/lipstick/sandbox"
	"github.com/lipstick-dev/lipstick/sandbox/egress"
)

// Platform constraint: macOS Seatbelt's (remote tcp ...) filter accepts only
// "*" or "localhost" as hostnames — arbitrary domains/IPs are rejected by
// sandbox-exec at profile compile time. Domain-level egress allowlists on
// macOS require a local HTTP/SOCKS proxy (the Anthropic SRT architecture);
// until a proxy is configured we support only localhost/wildcard entries and
// reject anything else with ErrUnsupported rather than failing at runtime.

type seatbeltPlatform struct {
	opts   Options
	binary string
}

func newPlatform(opts Options) (platform, error) {
	bin := opts.Binary
	if bin == "" {
		bin = "sandbox-exec"
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("%w: %s not found on this host", sandbox.ErrUnavailable, bin)
	}
	return &seatbeltPlatform{opts: opts, binary: resolved}, nil
}

func (p *seatbeltPlatform) info() sandbox.BackendInfo {
	name := p.opts.Name
	if name == "" {
		name = "seatbelt"
	}
	return sandbox.BackendInfo{
		Name:        name,
		Enforcement: sandbox.EnforcementHost,
		Version:     "1",
		Caps: sandbox.Capabilities{
			ReadOnlyFS:       true,
			WorkspaceWrite:   true,
			FullAccess:       true,
			NetworkOff:       true,
			NetworkAllowlist: true,
		},
	}
}

func (p *seatbeltPlatform) wrap(policy sandbox.Policy, workDir string, cmd sandbox.Command) (*sandbox.Wrapped, error) {
	cleanup := func() {}
	env := append([]string{}, cmd.Env...)
	if policy.Network == sandbox.NetworkAllowlist && !egress.LoopbackOnly(policy.Allowlist) {
		proxy, err := egress.Start("127.0.0.1:0", policy.Allowlist)
		if err != nil {
			return nil, err
		}
		cleanup = func() { _ = proxy.Close() }
		env = append(env, proxy.Env()...)
		// Seatbelt can only name localhost. Loopback entries stay as they
		// are; every other host is reached only through the proxy, and the
		// profile allows that one port.
		keep := make([]string, 0, len(policy.Allowlist)+1)
		for _, entry := range policy.Allowlist {
			if egress.LoopbackOnly([]string{entry}) {
				keep = append(keep, entry)
			}
		}
		policy.Allowlist = append(keep, "localhost:"+proxy.Port())
	}
	profile, err := BuildSeatbeltProfile(policy, workDir, !p.opts.NoTemp)
	if err != nil {
		cleanup()
		return nil, err
	}
	args := append([]string{"-p", profile, "--", cmd.Path}, cmd.Args...)
	out := exec.Command(p.binary, args...)
	out.Dir = cmd.Dir
	out.Env = env
	out.Stdin = cmd.Stdin
	out.Stdout = cmd.Stdout
	out.Stderr = cmd.Stderr
	return &sandbox.Wrapped{Cmd: out, Cleanup: cleanup}, nil
}

// BuildSeatbeltProfile renders an SBPL profile for policy. workDir and paths
// are canonicalized so symlinked macOS temp roots (/var -> /private/var)
// match Seatbelt's kernel paths.
func BuildSeatbeltProfile(policy sandbox.Policy, workDir string, allowTemp bool) (string, error) {
	cp, err := policy.Canonical(workDir)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	b.WriteString("(version 1)\n(deny default)\n")
	b.WriteString("(allow process*)\n(allow signal (target self))\n(allow sysctl-read)\n")
	b.WriteString("(allow file-read*)\n")
	b.WriteString("(allow file-write* (literal \"/dev/null\") (literal \"/dev/tty\"))\n")
	if allowTemp {
		if tmp, err := filepath.EvalSymlinks(os.TempDir()); err == nil {
			fmt.Fprintf(&b, "(allow file-write* (subpath %s))\n", sbplQuote(tmp))
		}
		if tmp, err := filepath.EvalSymlinks("/tmp"); err == nil {
			fmt.Fprintf(&b, "(allow file-write* (subpath %s))\n", sbplQuote(tmp))
		}
	}

	switch cp.Filesystem {
	case sandbox.FilesystemReadOnly:
	case sandbox.FilesystemWorkspaceWrite:
		roots, err := cp.WritableRoots(workDir)
		if err != nil {
			return "", err
		}
		for _, r := range roots {
			fmt.Fprintf(&b, "(allow file-write* (subpath %s))\n", sbplQuote(r))
		}
		for _, r := range cp.ReadOnlyPaths {
			fmt.Fprintf(&b, "(deny file-write* (subpath %s) (literal %s))\n", sbplQuote(r), sbplQuote(r))
		}
	case sandbox.FilesystemFullAccess:
		b.WriteString("(allow file-write*)\n")
	}

	switch cp.Network {
	case sandbox.NetworkOn:
		b.WriteString("(allow network*)\n")
	case sandbox.NetworkOff:
		b.WriteString("(deny network*)\n")
	case sandbox.NetworkAllowlist:
		b.WriteString("(deny network*)\n(allow network-outbound")
		for _, entry := range cp.Allowlist {
			host, port, err := splitAllowlistTarget(entry)
			if err != nil {
				return "", err
			}
			if host != "localhost" && host != "*" {
				return "", fmt.Errorf("%w: seatbelt remote tcp only accepts localhost or * (got %q); use a local proxy for domain allowlists", sandbox.ErrUnsupported, entry)
			}
			fmt.Fprintf(&b, " (remote tcp %s)", sbplQuote(net.JoinHostPort(host, port)))
		}
		b.WriteString(")\n")
	}
	return b.String(), nil
}

func splitAllowlistTarget(entry string) (string, string, error) {
	if entry == "*" || entry == "*:*" {
		return "*", "*", nil
	}
	host, port, err := net.SplitHostPort(entry)
	if err == nil {
		return strings.Trim(host, "[]"), port, nil
	}
	if entry == "localhost" {
		return "localhost", "*", nil
	}
	return "", "", fmt.Errorf("%w: allowlist entry %q must be host:port (e.g. localhost:8080)", sandbox.ErrInvalidPolicy, entry)
}

func sbplQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}
