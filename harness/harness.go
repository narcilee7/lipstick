package harness

import (
	"context"

	"github.com/lipstick-dev/lipstick/protocol"
)

type ProviderInfo struct {
	Name           string
	Version        string
	PinnedVersion  string // driver-tested harness version
	SupportedRange string // semver range the driver is known to work with
	Declared       CapabilitySet
}

// CapabilitySet is the effective capability set, probed after Runtime start —
// never a static advertisement.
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

type RuntimeSpec struct {
	WorkDir string
	Env     map[string]string
	Config  map[string]any // driver-specific
}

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
