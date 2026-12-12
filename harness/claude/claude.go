// Package claude implements a harness driver for Claude Code's
// bidirectional stream-json protocol: persistent NDJSON user messages on
// stdin, NDJSON SDK messages on stdout. Deliberately not the Agent SDK —
// embedding a Node runtime would violate the zero-external-runtime core.
//
// Process model honesty: the Claude CLI binds a session to its process, so
// this runtime is effectively single-session; Resume respawns the process
// with --resume. That asymmetry versus Pi/Codex is exactly what the
// contract exists to absorb.
package claude

import (
	"context"

	"github.com/lipstick-dev/lipstick/harness"
)

type Options struct {
	Path string // claude binary; defaults to "claude" resolved via PATH
	Args []string
}

var capabilities = harness.CapabilitySet{
	Streaming:          true,
	SessionResume:      true,
	Steering:           "none",    // no mid-run injection; Interrupt only
	CustomTools:        true,      // MCP servers via harness configuration
	SkillInjection:     true,      // native: .claude/skills/<name>/SKILL.md
	CustomSystemPrompt: true,      // --append-system-prompt
	Approval:           "observe", // permission modes decide; stream shows outcomes
	Compaction:         false,     // harness-managed, not controllable
}

func New(opts Options) harness.Provider {
	if opts.Path == "" {
		opts.Path = "claude"
	}
	return &provider{opts: opts}
}

type provider struct {
	opts Options
}

func (p *provider) Info() harness.ProviderInfo {
	return harness.ProviderInfo{
		Name:    "claude-code",
		Version: "stream-json",
		// Filled with real values once a conformance transcript run pins them.
		PinnedVersion:  "",
		SupportedRange: "",
		Declared:       capabilities,
	}
}

func (p *provider) Start(ctx context.Context, spec harness.RuntimeSpec) (harness.Runtime, error) {
	// Binder-produced arguments (--bare, --append-system-prompt, ...) are
	// definition-level and belong to this one process.
	p.opts.Args = append(p.opts.Args, spec.Args...)
	if spec.Model != "" {
		// Engine-level model preference; lipstick only tells the engine what
		// to run, it never proxies the traffic (ADR-0004).
		p.opts.Args = append(p.opts.Args, "--model", spec.Model)
	}
	rt := newRuntime(p.opts, spec.WorkDir)
	rt.env = spec.Env
	rt.wrap = spec.Wrap
	if err := rt.spawn(); err != nil {
		return nil, err
	}
	return rt, nil
}

var _ harness.Provider = (*provider)(nil)
