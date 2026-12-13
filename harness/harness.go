package harness

import (
	"context"
	"os"
	"os/exec"
	"sort"

	"github.com/lipstick-dev/lipstick/protocol"
)

type ProviderInfo struct {
	Name           string
	Version        string
	PinnedVersion  string // driver-tested harness version
	SupportedRange string // semver range the driver is known to work with
	Declared       CapabilitySet
}

// CapabilitySet is the effective capability set: what this driver actually
// wired, checked against the running engine where the protocol allows.
//
// The distinction matters (ADR-0010): a capability is a promise the host acts
// on. Claiming fork support without a Forkable implementation, or custom tools
// without a configuration path, makes the host and the user plan around
// something that does not exist. Features that this driver implements but the
// engine may lack are narrowed at Start (version/protocol probe); features with
// no negotiation are only claimed when the wiring exists.
type CapabilitySet struct {
	Streaming              bool
	SessionResume          bool
	SessionFork            bool
	Steering               string // "none" | "single" | "queued"
	CustomTools            bool
	CustomSystemPrompt     bool
	SkillInjection         bool
	Approval               string // "none" | "observe" | "intercept"
	NativeTerminal         bool
	ModelSwitch            bool
	Compaction             bool
	SandboxPolicyInjection bool
}

// Map renders the set as the flat snapshot carried by system_init.
func (c CapabilitySet) Map() map[string]bool {
	return map[string]bool{
		"streaming":                c.Streaming,
		"session_resume":           c.SessionResume,
		"session_fork":             c.SessionFork,
		"custom_tools":             c.CustomTools,
		"custom_system_prompt":     c.CustomSystemPrompt,
		"skill_injection":          c.SkillInjection,
		"native_terminal":          c.NativeTerminal,
		"model_switch":             c.ModelSwitch,
		"compaction":               c.Compaction,
		"sandbox_policy_injection": c.SandboxPolicyInjection,
		"steering":                 c.Steering != "" && c.Steering != "none",
		"approval":                 c.Approval != "" && c.Approval != "none",
	}
}

type RuntimeSpec struct {
	WorkDir string
	Env     map[string]string
	Config  map[string]any // driver-specific
	// Args are definition-level engine arguments produced by the resource
	// binder (--bare, --append-system-prompt, --model, ...). They belong to
	// the runtime, not a session: engines that keep one process for many
	// sessions (Pi, Codex) cannot vary them per session.
	Args []string
	// Model is the definition's preferred model for engines that take it at
	// process start (--model). Per-session engines use SessionSpec.Model.
	Model string
	// Wrap, when set, prepares the harness process for sandboxed execution
	// (sandbox.Backend). It is applied by drivers at spawn time, so a driver
	// never needs to know which enforcement mechanism is in use.
	//
	// Enforcement is per runtime, not per session: engines that share one
	// process across sessions (Pi, Codex) cannot vary it later. Per-session
	// isolation for those engines belongs to the harness-internal sandbox
	// translation, not to process wrapping.
	Wrap ProcessWrapper
}

// ProcessWrapper rewrites a command so it runs inside an isolation mechanism.
// The cleanup runs after the process exits.
type ProcessWrapper func(cmd *exec.Cmd) (*exec.Cmd, func(), error)

// SessionSpec is what the host asks a driver to open.
//
// The fields beyond ID/Name carry the world the agent should run in, which is
// what makes "the same definition on another engine" possible: the binder
// decides the workspace layout, the driver applies it in its own way. Drivers
// that cannot honor a field leave it unused rather than failing — the binder's
// loss report already told the user what the engine supports.
type SessionSpec struct {
	ID   string // lipstick session identity
	Name string

	// WorkDir is the agent's world for this session. Empty means the
	// driver's own default.
	WorkDir string
	// Env is extra environment for the harness process or session.
	Env map[string]string
	// Args are engine-specific command-line arguments produced by the
	// resource binder (for example --append-system-prompt). Drivers append
	// them to their own base arguments.
	Args []string
	// SystemPrompt is persona/instructions routed through the engine's
	// system-prompt mechanism when it has one.
	SystemPrompt string
	// ResourcesDigest identifies the exact resource snapshot this session is
	// bound to, so a session remains explainable after the definition
	// changes.
	ResourcesDigest string
	// Model is the definition's preferred model. Drivers pass it to the
	// engine through their native mechanism when they have one; an empty
	// value means "engine default". lipstick still never proxies model
	// traffic (ADR-0004) — it only tells the engine what to run.
	Model string
	// Sandbox is a harness-native sandbox policy (already translated by
	// sandbox.Translate). Drivers that advertise SandboxPolicyInjection apply
	// it to their native turn/thread parameters. Nil means "no override".
	Sandbox map[string]any
}

// SessionRef is an opaque, driver-encoded resumable reference
// (session file path, thread id, opaque id).
type SessionRef struct {
	Driver string
	Value  string
}

type RunResult struct {
	StopReason string
	Usage      protocol.UsagePayload
}

type RunHandle interface {
	Events() <-chan protocol.Event
	// Wait resolves when the turn completes. Session-level quiet is signaled
	// separately via EventSessionState(SessionSettled).
	Wait() (RunResult, error)
	Cancel(ctx context.Context) error
}

type BoundSession interface {
	Ref() SessionRef
	Run(ctx context.Context, input protocol.Input) (RunHandle, error)
	Close(ctx context.Context) error
}

type Runtime interface {
	Capabilities() CapabilitySet
	NewSession(ctx context.Context, spec SessionSpec) (BoundSession, error)
	Close(ctx context.Context) error
}

type Provider interface {
	Info() ProviderInfo
	Start(ctx context.Context, spec RuntimeSpec) (Runtime, error)
}

// Optional capability interfaces. Drivers implement them independently;
// hosts discover them via type assertion on Runtime/BoundSession.

type Resumable interface {
	Resume(ctx context.Context, ref SessionRef) (BoundSession, error)
}

// SandboxConfigurable is implemented by a bound session that accepts a
// harness-native sandbox policy after creation. The host applies it on open
// and on resume, so a resumed thread is not stuck with a policy the definition
// no longer asks for.
type SandboxConfigurable interface {
	SetSandbox(policy map[string]any) error
}

type Steerable interface {
	Steer(ctx context.Context, input protocol.Input) error
}

type Forkable interface {
	Fork(ctx context.Context, spec ForkSpec) (SessionRef, error)
}

type Interruptible interface {
	Interrupt(ctx context.Context) error
}

type ModelSwitchable interface {
	SetModel(ctx context.Context, ref ModelRef) error
}

type CompactionControl interface {
	Compact(ctx context.Context, instructions string) (CompactionResult, error)
}

type ForkSpec struct {
	Source SessionRef
	At     string // driver-specific cursor (entry id, message id, ...)
}

type ModelRef struct {
	Provider string
	Model    string
}

type CompactionResult struct {
	Summary      string
	TokensBefore int
	TokensAfter  int
}

// EnvList flattens a spec environment into the "K=V" form os/exec wants.
//
// Drivers use it when spawning: a definition's env is part of the agent's
// world, not an implementation detail of one engine.
// EnvList renders a definition's environment as the child's environment: the
// inherited one first, then these values on top.
//
// Layering is the only correct semantic. A harness is a program with a PATH, a
// HOME and a language runtime: passing only the definition's variables started
// the engine without them, and every real engine exited immediately ("run:
// write |1: file already closed", which is what a dead child looks like from
// the writer's side). Found by running an agent that declared one `env:` entry.
//
// Later entries win, so `os.Environ()` first is what makes the definition's
// values overrides rather than the whole world.
func EnvList(env map[string]string) []string {
	base := os.Environ()
	if len(env) == 0 {
		// nil, not an empty slice: process.Spec.Env documents nil as "inherit",
		// and callers rely on that to mean "do nothing".
		return nil
	}
	out := make([]string, 0, len(base)+len(env))
	out = append(out, base...)
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys) // deterministic argv/env for transcripts and tests
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}
