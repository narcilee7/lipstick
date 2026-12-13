// Package environment defines the contract for the worlds an agent can act
// on: a local workspace, a remote SSH host, a browser, or a container.
//
// An Environment answers two orthogonal questions (architecture v2 §9.1):
//
//   - Data plane: which tools the environment contributes (ToolSources for MCP
//     servers, or native capability tools via ToolRegistrar).
//   - Execution plane: where a harness bound to it prefers to run
//     (PlacementHint). A harness running in a container is not limited to that
//     container's filesystem, and binding an environment never implies access
//     to every resource on it.
//
// Drivers are thin capability providers; shared behavior is verified by
// environment/conformance (ADR-0006).
package environment

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/lipstick-dev/lipstick/capability"
)

// Well-known driver kinds. Custom drivers may use their own kind string.
const (
	KindFilesystem = "filesystem"
	KindSSH        = "ssh"
	KindBrowser    = "browser"
	KindContainer  = "container"
)

// Errors environments report. Callers branch on these rather than on
// platform-specific messages.
var (
	// ErrClosed: the environment or session has been closed.
	ErrClosed = errors.New("environment: closed")
	// ErrUnsupported: the driver cannot provide the requested capability.
	ErrUnsupported = errors.New("environment: unsupported operation")
	// ErrPathEscape: a relative path resolved outside the session workspace.
	ErrPathEscape = errors.New("environment: path escapes workspace")
	// ErrNotFound: the requested path or target does not exist.
	ErrNotFound = errors.New("environment: not found")
)

// Capabilities declares what an environment can do. Hosts check these before
// relying on optional interfaces.
type Capabilities struct {
	// Filesystem: the session implements FileAccess.
	Filesystem bool
	// Shell: the session implements CommandRunner.
	Shell bool
	// Browser: the session drives a web browser.
	Browser bool
	// Persistent: workspace files survive session close and host restart.
	Persistent bool
}

// EnvInfo identifies an environment instance and its effective capabilities.
type EnvInfo struct {
	Name    string // stable instance name, e.g. "workspace", "prod-bastion"
	Kind    string // driver kind, e.g. KindFilesystem, KindSSH
	Version string
	Caps    Capabilities
}

// PlacementKind tells the scheduler where a harness bound to an environment
// runs most naturally.
type PlacementKind string

const (
	PlacementLocal     PlacementKind = "local"
	PlacementSSH       PlacementKind = "ssh"
	PlacementContainer PlacementKind = "container"
	PlacementRemote    PlacementKind = "remote"
)

// PlacementHint is the environment's preferred execution placement. It is a
// hint, not a constraint: the host may run the harness locally while reaching
// a remote environment through its tools.
type PlacementHint struct {
	Kind    PlacementKind
	Host    string            // SSH target, container ref, or remote endpoint
	WorkDir string            // default working directory on that placement
	Env     map[string]string // non-secret environment defaults
}

// ToolSource describes an external MCP server contributed by an environment.
// In-process tools are exposed through ToolRegistrar instead.
type ToolSource struct {
	Name      string // tool prefix, e.g. "github"; must not contain "__"
	Transport string // "stdio" or "http"
	Command   []string
	WorkDir   string
	Env       map[string]string
	Endpoint  string
	// Headers carries per-connection HTTP headers (e.g. a short-lived token
	// injected by the credential store). It is never materialized to disk.
	Headers map[string]string
	// HeadersFunc resolves headers per request, for credentials that change
	// while a session is running. A value captured at bind time is a token that
	// expires; this is a question asked again each time (see ADR-0041).
	HeadersFunc func(ctx context.Context) (map[string]string, error)
}

// SessionSpec asks an environment to open an isolated view for one lipstick
// session.
type SessionSpec struct {
	ID      string
	WorkDir string         // optional override; empty uses the environment default
	Config  map[string]any // driver-specific options
}

// Environment is the port every environment driver implements.
type Environment interface {
	// Info reports the environment identity and effective capabilities.
	Info() EnvInfo
	// Placement reports the preferred harness placement for this environment.
	Placement() PlacementHint
	// Open prepares a session-scoped view (workspace, browser context, remote
	// directory). Two Open calls must return independent views unless the
	// driver explicitly declares shared state.
	Open(ctx context.Context, spec SessionSpec) (Session, error)
	// Close releases environment-level resources. Open sessions should be
	// closed first. Close is idempotent.
	Close(ctx context.Context) error
}

// Session is one environment view bound to a lipstick session.
type Session interface {
	// WorkDir is the directory a harness bound to this session uses as cwd.
	WorkDir() string
	// ToolSources lists external MCP servers this environment contributes.
	ToolSources(ctx context.Context) ([]ToolSource, error)
	// Close releases session-scoped resources (tabs, temp dirs, tunnels).
	// Close is idempotent; operations after Close return ErrClosed.
	Close(ctx context.Context) error
}

// Optional session capabilities. Drivers implement these independently; hosts
// discover them via type assertion on Session.

// FileAccess reads and mutates workspace files. Relative paths are resolved
// against WorkDir and must not escape it. It lets the resource binder
// materialize skills and memory without knowing whether the workspace is
// local, SSH, or a container.
type FileAccess interface {
	ReadFile(ctx context.Context, path string) ([]byte, error)
	WriteFile(ctx context.Context, path string, data []byte, perm fs.FileMode) error
	Stat(ctx context.Context, path string) (fs.FileInfo, error)
	ReadDir(ctx context.Context, path string) ([]fs.DirEntry, error)
	Remove(ctx context.Context, path string) error
}

// CommandSpec is one command executed inside an environment.
type CommandSpec struct {
	Path    string
	Args    []string
	Dir     string // relative to WorkDir when relative; empty means WorkDir
	Env     map[string]string
	Stdin   []byte
	Timeout time.Duration
}

// CommandResult captures a completed command. A non-zero exit code is
// reported in ExitCode, not as an error; err is reserved for failures to run
// or wait for the command.
type CommandResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// CommandRunner executes commands inside the environment (local shell, SSH,
// container exec).
type CommandRunner interface {
	RunCommand(ctx context.Context, spec CommandSpec) (CommandResult, error)
}

// ToolRegistrar exposes native in-process tools (filesystem, browser, remote
// shell) directly to the capability registry, avoiding a subprocess hop.
type ToolRegistrar interface {
	// RegisterTools adds this session's tools to reg and returns the list of
	// registered names so the caller can revoke exactly its own tools.
	RegisterTools(ctx context.Context, reg *capability.Registry) ([]string, error)
}

// Validate checks a tool source descriptor.
func (s ToolSource) Validate() error {
	if s.Name == "" {
		return errors.New("environment: tool source name is required")
	}
	switch s.Transport {
	case "stdio":
		if len(s.Command) == 0 {
			return fmt.Errorf("environment: tool source %q: command is required", s.Name)
		}
	case "http":
		if s.Endpoint == "" {
			return fmt.Errorf("environment: tool source %q: endpoint is required", s.Name)
		}
	default:
		return fmt.Errorf("environment: tool source %q: invalid transport %q", s.Name, s.Transport)
	}
	return nil
}
