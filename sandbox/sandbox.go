// Package sandbox defines the session-level sandbox policy and the contract
// for enforcing it (architecture v2 §9.2).
//
// Policy and enforcement are orthogonal: approval decides whether an action
// may run, while the sandbox decides what the action can touch once it runs.
// A policy has two execution contexts:
//
//   - Harness-internal: translated into the harness's native sandbox config
//     via Translate (e.g. Codex sandboxPolicy, Claude SRT).
//   - Host-level: wrapping the harness or tool process with an OS/container
//     backend (sandbox.Backend, e.g. macOS Seatbelt or Linux bubblewrap).
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// FilesystemMode is the policy-level filesystem access granted to a session.
type FilesystemMode string

const (
	// FilesystemReadOnly denies all writes to the workspace (and everywhere
	// else, except optional scratch space configured by the backend).
	FilesystemReadOnly FilesystemMode = "read-only"
	// FilesystemWorkspaceWrite allows writes inside the workspace and any
	// approved ExtraWritablePaths, while keeping ProtectedPaths read-only.
	FilesystemWorkspaceWrite FilesystemMode = "workspace-write"
	// FilesystemFullAccess lifts filesystem restrictions entirely.
	FilesystemFullAccess FilesystemMode = "full-access"
)

// NetworkMode is the policy-level egress control.
type NetworkMode string

const (
	// NetworkOff denies all outbound network access.
	NetworkOff NetworkMode = "off"
	// NetworkAllowlist permits egress only to Policy.Allowlist entries.
	NetworkAllowlist NetworkMode = "allowlist"
	// NetworkOn permits unrestricted outbound access.
	NetworkOn NetworkMode = "on"
)

// Enforcement selects which layer enforces the policy.
type Enforcement string

const (
	// EnforcementHarness delegates isolation to the harness's native sandbox.
	EnforcementHarness Enforcement = "harness"
	// EnforcementHost wraps the process with OS primitives (Seatbelt/bwrap).
	EnforcementHost Enforcement = "host"
	// EnforcementContainer places the process in a container backend.
	EnforcementContainer Enforcement = "container"
	// EnforcementMicroVM places the process in a microVM backend.
	EnforcementMicroVM Enforcement = "microvm"
)

var (
	// ErrInvalidPolicy: the policy is malformed or contradictory.
	ErrInvalidPolicy = errors.New("sandbox: invalid policy")
	// ErrUnsupported: the backend or harness cannot enforce the requested
	// policy dimension (e.g. domain allowlist on bubblewrap without a proxy).
	ErrUnsupported = errors.New("sandbox: unsupported policy")
	// ErrUnavailable: the requested enforcement mechanism is missing on this
	// host (e.g. bubblewrap is not installed).
	ErrUnavailable = errors.New("sandbox: enforcement unavailable")
)

// DefaultProtectedPaths are repository metadata paths kept read-only under
// workspace-write unless Policy.AllowGitWrite is set.
var DefaultProtectedPaths = []string{".git", ".codex", ".agents"}

// Policy is the session-level sandbox binding decision. It is independent of
// the harness and of the runtime backend.
type Policy struct {
	Filesystem FilesystemMode `json:"filesystem" yaml:"filesystem"`
	Network    NetworkMode    `json:"network" yaml:"network"`
	// Allowlist holds egress targets ("example.com", "*.example.com",
	// "127.0.0.1:8080") when Network is NetworkAllowlist.
	Allowlist []string `json:"allowlist,omitempty" yaml:"allowlist,omitempty"`
	// ReadOnlyPaths adds paths (relative to the workspace or absolute) that
	// must stay read-only even under workspace-write.
	ReadOnlyPaths []string `json:"read_only_paths,omitempty" yaml:"read_only_paths,omitempty"`
	// ExtraWritablePaths grants write access outside the workspace, normally
	// added through an approved Amendment.
	ExtraWritablePaths []string `json:"extra_writable_paths,omitempty" yaml:"extra_writable_paths,omitempty"`
	// AllowGitWrite disables the default .git/.codex/.agents write protection.
	AllowGitWrite bool `json:"allow_git_write,omitempty" yaml:"allow_git_write,omitempty"`
	// Enforcement selects the layer that executes the policy. When empty,
	// backends choose their native enforcement.
	Enforcement Enforcement `json:"enforcement,omitempty" yaml:"enforcement,omitempty"`
	// Image names the container image for EnforcementContainer. Ignored by
	// other backends. Empty means the backend's default (or
	// $LIPSTICK_SANDBOX_IMAGE).
	Image string `json:"image,omitempty" yaml:"image,omitempty"`
	// DockerHost points the container backend at a remote daemon
	// (ssh://user@cloud-host or tcp://host:2376). This is the hosted-cloud
	// path: the sandbox runs on a remote machine, the CLI streams stdio over
	// the connection, and no vendor API is involved (ADR-0037).
	DockerHost string `json:"docker_host,omitempty" yaml:"docker_host,omitempty"`
}

// DefaultPolicy returns the conservative default: read-only workspace with no
// network access. Enforcement is left to the backend: the policy says what
// must be true, not which mechanism makes it true (ADR-0009).
func DefaultPolicy() Policy {
	return Policy{
		Filesystem: FilesystemReadOnly,
		Network:    NetworkOff,
	}
}

// Validate checks policy fields without touching the filesystem.
func (p Policy) Validate() error {
	switch p.Filesystem {
	case FilesystemReadOnly, FilesystemWorkspaceWrite, FilesystemFullAccess:
	default:
		return fmt.Errorf("%w: unknown filesystem mode %q", ErrInvalidPolicy, p.Filesystem)
	}
	switch p.Network {
	case NetworkOff, NetworkOn:
	case NetworkAllowlist:
		if len(p.Allowlist) == 0 {
			return fmt.Errorf("%w: network allowlist requires at least one entry", ErrInvalidPolicy)
		}
		for _, entry := range p.Allowlist {
			if strings.TrimSpace(entry) == "" {
				return fmt.Errorf("%w: empty network allowlist entry", ErrInvalidPolicy)
			}
		}
	default:
		return fmt.Errorf("%w: unknown network mode %q", ErrInvalidPolicy, p.Network)
	}
	switch p.Enforcement {
	case "", EnforcementHarness, EnforcementHost, EnforcementContainer, EnforcementMicroVM:
	default:
		return fmt.Errorf("%w: unknown enforcement %q", ErrInvalidPolicy, p.Enforcement)
	}
	return nil
}

// Amendment records a policy widening granted by an approval decision (for
// example Codex's acceptWithExecpolicyAmendment). Amendments only add paths or
// allowlist entries; they never flip read-only to full-access or off to on.
type Amendment struct {
	AddWritablePaths []string
	AddNetworkAllow  []string
}

// Apply returns a copy of p with the amendment applied, normalized and
// deduplicated. Validation of the resulting policy is the caller's job.
func (p Policy) Apply(a Amendment) Policy {
	out := p
	out.ExtraWritablePaths = appendUnique(out.ExtraWritablePaths, a.AddWritablePaths...)
	if len(a.AddNetworkAllow) > 0 {
		if out.Network == NetworkOff || out.Network == "" {
			out.Network = NetworkAllowlist
		}
		out.Allowlist = appendUnique(out.Allowlist, a.AddNetworkAllow...)
	}
	return out
}

// Canonical returns a normalized copy of p with all relative paths resolved
// against workDir (symlinks evaluated where possible), default protected
// paths applied, and duplicate entries removed.
func (p Policy) Canonical(workDir string) (Policy, error) {
	if err := p.Validate(); err != nil {
		return Policy{}, err
	}
	out := p
	out.Allowlist = canonicalStrings(p.Allowlist, nil)
	out.ExtraWritablePaths = nil
	if p.Filesystem == FilesystemWorkspaceWrite {
		for _, w := range p.ExtraWritablePaths {
			abs, err := resolveLocal(workDir, w)
			if err != nil {
				return Policy{}, err
			}
			out.ExtraWritablePaths = appendUnique(out.ExtraWritablePaths, abs)
		}
	}
	var protected []string
	if p.Filesystem == FilesystemWorkspaceWrite {
		protected = append(protected, p.ReadOnlyPaths...)
		if !p.AllowGitWrite {
			protected = append(protected, DefaultProtectedPaths...)
		}
	}
	out.ReadOnlyPaths = nil
	for _, r := range protected {
		abs, err := resolveLocal(workDir, r)
		if err != nil {
			return Policy{}, err
		}
		out.ReadOnlyPaths = appendUnique(out.ReadOnlyPaths, abs)
	}
	return out, nil
}

// WritableRoots returns the canonical writable roots for a session rooted at
// workDir: empty for read-only and full-access (which is unrestricted), and
// [workDir, ExtraWritablePaths...] for workspace-write.
func (p Policy) WritableRoots(workDir string) ([]string, error) {
	cp, err := p.Canonical(workDir)
	if err != nil {
		return nil, err
	}
	if cp.Filesystem != FilesystemWorkspaceWrite {
		return nil, nil
	}
	root, err := resolveLocal(workDir, ".")
	if err != nil {
		return nil, err
	}
	return append([]string{root}, cp.ExtraWritablePaths...), nil
}

func resolveLocal(workDir, p string) (string, error) {
	abs := p
	if !filepath.IsAbs(abs) {
		base := workDir
		if base == "" {
			var err error
			base, err = os.Getwd()
			if err != nil {
				return "", err
			}
		}
		abs = filepath.Join(base, p)
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	// The leaf may not exist yet (e.g. a future .git directory); resolve the
	// deepest existing ancestor so symlinked prefixes (/var -> /private/var)
	// still normalize consistently.
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{resolved}, tail...)...), nil
		}
	}
}

func appendUnique(dst []string, items ...string) []string {
	for _, item := range items {
		if !slices.Contains(dst, item) {
			dst = append(dst, item)
		}
	}
	return dst
}

func canonicalStrings(in []string, norm func(string) string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if norm != nil {
			s = norm(s)
		}
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
