// Package pi implements a harness driver for the Pi coding agent's
// RPC mode (`pi --mode rpc`): JSONL commands on stdin, JSONL responses
// and session events on stdout.
package pi

import (
	"context"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/process"
)

// capabilities mirrors the Pi RPC surface as wired in this driver; refined
// after conformance runs pin a version.
var capabilities = harness.CapabilitySet{
	Streaming:          true,
	SessionResume:      true,
	SessionFork:        true,
	Steering:           "queued",
	CustomTools:        true,
	SkillInjection:     true,
	Approval:           "observe", // extension UI interception not yet wired
	ModelSwitch:        true,
	Compaction:         true,
	CustomSystemPrompt: true,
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
	proc, err := process.Start(process.Spec{
		Path: p.opts.Path,
		Args: args,
		Dir:  spec.WorkDir,
	})
	if err != nil {
		return nil, err
	}
	rt := newRuntime()
	rt.attach(proc.Stdin(), proc.Stdout())
	rt.closeFn = func() { _ = proc.Stdin().Close() } // best-effort: stdin is already gone if the child exited
	go func() {
		err := proc.Wait()
		rt.onExit(err)
	}()
	return rt, nil
}
