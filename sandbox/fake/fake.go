// Package fake provides a scriptable sandbox backend for tests.
package fake

import (
	"context"
	"os/exec"
	"sync"

	"github.com/lipstick-dev/lipstick/sandbox"
)

// Options configures the fake backend.
type Options struct {
	Name string
	Caps sandbox.Capabilities
	// WrapErr, when set, is returned by Wrap.
	WrapErr error
	// PassThrough runs commands unwrapped when true (default). Set false to
	// assert only Wrap's recording without executing the command.
	PassThrough bool
}

// New builds a fake sandbox backend.
func New(opts Options) *Backend {
	if opts.Name == "" {
		opts.Name = "fake"
	}
	return &Backend{opts: opts}
}

// Backend records wrapped invocations.
type Backend struct {
	opts Options

	mu       sync.Mutex
	closed   bool
	policies []sandbox.Policy
	commands []sandbox.Command
}

func (b *Backend) Info() sandbox.BackendInfo {
	return sandbox.BackendInfo{
		Name:        b.opts.Name,
		Enforcement: sandbox.EnforcementHost,
		Version:     "1",
		Caps:        b.opts.Caps,
	}
}

func (b *Backend) Wrap(ctx context.Context, policy sandbox.Policy, workDir string, cmd sandbox.Command) (*sandbox.Wrapped, error) {
	if b.opts.WrapErr != nil {
		return nil, b.opts.WrapErr
	}
	cp, err := policy.Canonical(workDir)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, context.Canceled
	}
	b.policies = append(b.policies, cp)
	b.commands = append(b.commands, cmd)
	if b.opts.PassThrough {
		out := exec.CommandContext(ctx, cmd.Path, cmd.Args...)
		out.Dir = cmd.Dir
		out.Env = cmd.Env
		out.Stdin = cmd.Stdin
		out.Stdout = cmd.Stdout
		out.Stderr = cmd.Stderr
		return &sandbox.Wrapped{Cmd: out, Cleanup: func() {}}, nil
	}
	return &sandbox.Wrapped{Cleanup: func() {}}, nil
}

func (b *Backend) Close(_ context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return nil
}

// Calls returns the canonicalized policies and commands passed to Wrap.
func (b *Backend) Calls() ([]sandbox.Policy, []sandbox.Command) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := append([]sandbox.Policy(nil), b.policies...)
	c := append([]sandbox.Command(nil), b.commands...)
	return p, c
}

var _ sandbox.Backend = (*Backend)(nil)
