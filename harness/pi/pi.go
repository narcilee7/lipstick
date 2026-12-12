// Package pi implements a harness driver for the Pi coding agent's
// RPC mode (`pi --mode rpc`): JSONL commands on stdin, JSONL responses
// and session events on stdout.
package pi

import (
	"context"
	"time"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/probe"
	"github.com/lipstick-dev/lipstick/internal/process"
)

// capabilities is what this driver actually wires, not what Pi can do.
//
// Removed claims that were never implemented: fork (no Forkable), model switch
// (no ModelSwitchable), compaction (no CompactionControl) and approval
// observation (the event converter surfaces no approval frames). Custom tools
// are real: the binder writes .pi/mcp.json, which Pi reads in the project.
var capabilities = harness.CapabilitySet{
	Streaming:      true,
	SessionResume:  true,
	Steering:       "queued",
	CustomTools:    true,
	SkillInjection: true, // skills are workspace files the agent reads on demand
	Approval:       "none",
	// No documented RPC mechanism sets the system prompt; the binder injects
	// persona through AGENTS.md. Claiming true would make the host promise
	// something this driver cannot keep.
	CustomSystemPrompt: false,
}

type Options struct {
	Path string   // pi binary; defaults to "pi" resolved via PATH
	Args []string // extra CLI args (--provider, --model, ...)
}

func New(opts Options) harness.Provider {
	if opts.Path == "" {
		opts.Path = "pi"
	}
	return &provider{opts: opts}
}

type provider struct {
	opts Options
}

func (p *provider) Info() harness.ProviderInfo {
	return harness.ProviderInfo{
		Name:    "pi",
		Version: "rpc",
		// Filled with real values once a conformance transcript run pins them.
		PinnedVersion:  "",
		SupportedRange: "",
		Declared:       capabilities,
	}
}

func (p *provider) Start(ctx context.Context, spec harness.RuntimeSpec) (harness.Runtime, error) {
	args := append([]string{"--mode", "rpc", "--no-session"}, p.opts.Args...)
	// Binder-produced engine arguments are definition-level, so they belong to
	// the process, not to a session.
	args = append(args, spec.Args...)
	if spec.Model != "" {
		args = append(args, "--model", spec.Model)
	}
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
	rt := newRuntime()
	rt.caps = capabilities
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
	rt.attach(proc.Stdin(), proc.Stdout())
	rt.closeFn = func() { _ = proc.Stdin().Close() } // best-effort: stdin is already gone if the child exited
	go func() {
		err := proc.Wait()
		rt.onExit(err)
	}()
	return rt, nil
}
