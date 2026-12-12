// Package codex implements a harness driver for the Codex app-server:
// `codex app-server` speaking bidirectional JSON-RPC 2.0 over stdio,
// including server-initiated approval requests.
package codex

import (
	"context"
	"time"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/probe"
	"github.com/lipstick-dev/lipstick/internal/process"
	"github.com/lipstick-dev/lipstick/protocol"
)

// ApprovalHandler decides an approval request surfaced from the wire.
// nil means "deny everything" — safe default for unattended operation.
type ApprovalHandler func(ctx context.Context, req protocol.ApprovalRequestPayload) protocol.ApprovalDecision

type Options struct {
	Path string // codex binary; defaults to "codex" resolved via PATH
	Args []string
	// ApprovalHandler decides serverRequest/approval calls. When nil,
	// approvals are declined automatically.
	ApprovalHandler ApprovalHandler
}

// capabilities is what this driver actually wires. Removed claims that the
// engine supports but this driver never exercises: fork (no Forkable) and
// sandboxPolicy injection is real: turn/start carries SandboxPolicy (shape
// taken from `codex app-server generate-json-schema`). Custom tools are real:
// the binder passes mcp_servers.* through Codex's `-c` config overrides
// (verified against the installed CLI's `mcp list`).
var capabilities = harness.CapabilitySet{
	Streaming:              true,
	SessionResume:          true,
	Steering:               "single", // turn/steer, no queue semantics
	CustomTools:            true,
	CustomSystemPrompt:     true, // developerInstructions on thread/start
	Approval:               "intercept",
	SandboxPolicyInjection: true,
}

func New(opts Options) harness.Provider {
	if opts.Path == "" {
		opts.Path = "codex"
	}
	return &provider{opts: opts}
}

type provider struct {
	opts Options
}

func (p *provider) Info() harness.ProviderInfo {
	return harness.ProviderInfo{
		Name:    "codex",
		Version: "app-server",
		// Filled with real values once a conformance transcript run pins them.
		PinnedVersion:  "",
		SupportedRange: "",
		Declared:       capabilities,
	}
}

func (p *provider) Start(ctx context.Context, spec harness.RuntimeSpec) (harness.Runtime, error) {
	// Binder-produced arguments are definition-level, so they belong to the
	// app-server process rather than to one thread.
	args := append([]string{"app-server"}, p.opts.Args...)
	args = append(args, spec.Args...)
	proc, err := process.Start(process.Spec{
		Path: p.opts.Path,
		Args: args,
		Dir:  spec.WorkDir,
		Env:  harness.EnvList(spec.Env),
		Wrap: process.Wrapper(spec.Wrap),
	})
	if err != nil {
		return nil, err
	}
	rt := newRuntime(spec.WorkDir, p.opts.ApprovalHandler)
	rt.version = "unknown"
	if v, err := probe.EngineVersion(ctx, p.opts.Path); err == nil {
		rt.version = v
	}
	info := p.Info()
	if verr := harness.EnforceVersion(rt.version, info.PinnedVersion, info.SupportedRange); verr != nil {
		_ = proc.Terminate(time.Second)
		return nil, verr
	}
	rt.model = spec.Model
	rt.connect(proc.Stdin(), proc.Stdout(), func() error { return proc.Stdin().Close() })
	if err := rt.handshake(ctx); err != nil {
		rt.conn.Close()
		_ = proc.Terminate(2 * time.Second) // best-effort cleanup; the handshake error is what matters
		return nil, err
	}
	go func() {
		// Exit status is delivered through onExit; the error has no caller.
		_ = proc.Wait()
		rt.onExit()
	}()
	return rt, nil
}
