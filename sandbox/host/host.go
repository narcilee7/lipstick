// Package host wraps local processes with OS-level sandboxing:
//
//   - macOS: Seatbelt (sandbox-exec)
//   - Linux (including WSL2): bubblewrap (bwrap)
//   - Windows / other OSes: reported as ErrUnavailable until a native
//     enforcer (restricted token + DACL + firewall, or Capsicum) is wired;
//     callers should fall back to WSL2, a container backend, or a cloud
//     sandbox rather than running unenforced.
package host

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/lipstick-dev/lipstick/sandbox"
)

// Options configures the host sandbox backend.
type Options struct {
	// Name overrides the backend instance name.
	Name string
	// Binary overrides the sandbox executable path (defaults to sandbox-exec
	// on macOS and bwrap on Linux).
	Binary string
	// NoTemp removes write access to the system temp directory in read-only
	// and workspace-write modes. Temp writes are allowed by default because
	// compilers and shell tools expect a scratch directory.
	NoTemp bool
}

// platform is the per-OS enforcement implementation selected at build time.
type platform interface {
	info() sandbox.BackendInfo
	wrap(policy sandbox.Policy, workDir string, cmd sandbox.Command) (*sandbox.Wrapped, error)
}

// Backend wraps local processes with OS sandbox primitives.
type Backend struct {
	plat platform

	mu     sync.Mutex
	closed bool
}

// New probes the host OS sandbox mechanism and returns a ready backend.
// On unsupported platforms or when the OS tool is missing, it returns
// sandbox.ErrUnavailable.
func New(opts Options) (*Backend, error) {
	plat, err := newPlatform(opts)
	if err != nil {
		return nil, err
	}
	return &Backend{plat: plat}, nil
}

func (b *Backend) Info() sandbox.BackendInfo {
	return b.plat.info()
}

// Wrap prepares cmd to run under policy. Callers must invoke Cleanup after
// the command finishes.
func (b *Backend) Wrap(ctx context.Context, policy sandbox.Policy, workDir string, cmd sandbox.Command) (*sandbox.Wrapped, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, errors.New("sandbox: host backend is closed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cp, err := policy.Canonical(workDir)
	if err != nil {
		return nil, err
	}
	if cp.Enforcement != "" && cp.Enforcement != sandbox.EnforcementHost {
		return nil, fmt.Errorf("%w: host backend cannot enforce %q", sandbox.ErrUnsupported, cp.Enforcement)
	}
	if cmd.Dir == "" {
		cmd.Dir = workDir
	}
	return b.plat.wrap(cp, workDir, cmd)
}

func (b *Backend) Close(_ context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return nil
}

var _ sandbox.Backend = (*Backend)(nil)
