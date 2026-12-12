package sandbox

import (
	"context"
	"io"
	"os/exec"
)

// Command is a process invocation to run inside a sandbox.
type Command struct {
	Path   string
	Args   []string
	Dir    string
	Env    []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Wrapped is a command prepared for sandboxed execution plus a cleanup hook
// (for example removing a temporary Seatbelt profile file).
type Wrapped struct {
	Cmd     *exec.Cmd
	Cleanup func()
}

// Capabilities declares which policy dimensions a Backend can actually
// enforce. A backend must return ErrUnsupported rather than silently dropping
// a restriction it cannot enforce.
type Capabilities struct {
	ReadOnlyFS       bool
	WorkspaceWrite   bool
	FullAccess       bool
	NetworkOff       bool
	NetworkAllowlist bool
}

// BackendInfo identifies an enforcement backend.
type BackendInfo struct {
	Name        string
	Enforcement Enforcement
	Version     string
	Caps        Capabilities
}

// Backend wraps process invocations with an isolation mechanism.
// Implementations must pass the shared suite in sandbox/conformance.
type Backend interface {
	// Info reports the backend identity and effective capabilities.
	Info() BackendInfo
	// Wrap prepares cmd to run under policy inside workDir. Callers must call
	// Cleanup when the command exits.
	Wrap(ctx context.Context, policy Policy, workDir string, cmd Command) (*Wrapped, error)
	// Close releases backend resources. Close is idempotent.
	Close(ctx context.Context) error
}

// Snapshotter is an optional capability of container/microVM/cloud backends
// (E2B, Fly Sprites, Daytona) that can checkpoint a running sandbox.
type Snapshotter interface {
	// Snapshot captures the current filesystem/memory state and returns an
	// opaque backend reference that can be passed to Restore.
	Snapshot(ctx context.Context) (SnapshotRef, error)
}

// SnapshotRef is an opaque handle to a captured sandbox state.
type SnapshotRef struct {
	Backend string
	ID      string
}
