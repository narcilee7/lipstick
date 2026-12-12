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

type SessionSpec struct {
	ID   string // lipstick session identity
	Name string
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
