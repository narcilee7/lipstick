// Package compose assembles one run: definition → resource projection →
// sandbox → tool plane → memory → host session.
//
// It is deliberately not a command layer. Flags, terminal rendering, approval
// prompts and exit messages belong to apps/cli; this package knows nothing
// about stdin/stdout. That split is what makes the pipeline embeddable by a
// future `serve` (same composition, different surface) instead of being
// reimplemented next to the CLI.
//
// Every step here is a composition of an existing package with its own
// contract: agent (definition), resource/binder (projection), sandbox (policy),
// environment + gateway/mcp (tools), memory (continuity), host (sessions).
// Nothing in this file is allowed to grow behavior of its own — if a step needs
// to do more than wire, it belongs in the package that owns it.
package compose

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/agentfile"
	"github.com/lipstick-dev/lipstick/credential"
	mcpingress "github.com/lipstick-dev/lipstick/gateway/mcp"
	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/memory"
	"github.com/lipstick-dev/lipstick/redact"
	"github.com/lipstick-dev/lipstick/resource"
	"github.com/lipstick-dev/lipstick/resource/binder"
	"github.com/lipstick-dev/lipstick/state"
	"github.com/lipstick-dev/lipstick/storage"
)

// Options describes one run. It mirrors the command's flags but carries no
// cobra types, so the pipeline can be driven by any surface.
type Options struct {
	AgentDir  string
	Harness   string // overrides the definition
	Binary    string // harness binary path
	StateDir  string
	SessionID string // resume an existing session
	Workspace string // overrides the definition's workspace
	Prompt    string
	NoPersist bool
	// Version is the lipstick build version, announced by the tool ingress.
	Version string
	// DelegateAgent, when set, is an external ACP agent our agent may hand
	// subtasks to through the delegate_task tool (ADR-0037).
	DelegateAgent []string

	// Registry and EventLog let a long-lived surface (serve) own one database
	// and share it across sessions. When both are set the pipeline does not
	// open SQLite and does not close these; the caller owns their lifetime.
	// NoPersist is ignored when they are provided.
	Registry storage.Store
	EventLog storage.EventLog

	// Memory, when set, is the durable memory scope shared by a long-lived
	// surface. One Store instance serializes writes across sessions and the
	// dreaming job; opening a Store per session would let concurrent
	// read-modify-write cycles lose entries.
	Memory *memory.Store

	// NoRecord disables the turn recorder. Background maintenance runs
	// (dreaming) must not append their own prompts to the agent's memory.
	NoRecord bool

	// Credentials overrides the local file store (embedders, tests). Nil uses
	// <state>/credentials.json.
	Credentials credential.Store

	// Redactor, when set, is the redaction policy this run registers its secrets
	// with. A long-lived surface passes one shared instance so a token leaked in
	// one session is redacted in the audit trail of the gateway too; a one-shot
	// run can leave it nil.
	Redactor *redact.Redactor

	// Provider overrides the driver the harness name would select. It exists
	// for embedders that bring their own driver and for tests that need a
	// scripted engine: the projection still reports the definition's harness,
	// so nothing downstream starts guessing about capabilities.
	Provider harness.Provider
}

// Projection is the answer to "what would this run do", with no side effects.
type Projection struct {
	Definition     agent.Definition
	Harness        string
	Workspace      string
	SnapshotDigest string
	Files          []resource.File
	Args           []string
	Report         resource.Report
	SandboxNotice  string
}

// Session is a live run: a bound harness session plus everything that had to
// be opened to make it real. The caller owns reading Events and must call
// Close exactly once (it is idempotent).
type Prepared struct {
	Def        agent.Definition
	Harness    string
	Snapshot   resource.Snapshot
	Profile    binder.Profile
	StateDir   string
	Workspace  string
	Plan       binder.Plan
	SocketPath string
	MCPServers []binder.MCPServer
	// MCPListener/MCPPort/MCPToken are set for remote placement: the ingress
	// is served over loopback HTTP and carried to the engine by an ssh
	// reverse tunnel. The listener is owned by the Prepared until Start
	// transfers it to the tool plane.
	MCPListener net.Listener
	MCPPort     int
	MCPToken    string
	// Placement is resolved during Prepare because a remote harness changes
	// the projection: the local MCP ingress is unreachable from the host.
	Placement placementDecision
}

// Prepare reads the definition and resources and computes the projection. It
// touches no files, starts no process and opens no database.
func Prepare(opts Options) (*Prepared, error) {
	def, err := agentfile.Load(opts.AgentDir)
	if err != nil {
		return nil, err
	}
	harnessName := def.Harness
	if opts.Harness != "" {
		harnessName = opts.Harness
	}

	snap, err := resource.Load(def.Dir)
	if err != nil {
		return nil, err
	}
	profile, ok := binder.ProfileFor(harnessName)
	if !ok {
		return nil, fmt.Errorf("unknown harness %q (known: %s)", harnessName, strings.Join(knownHarnesses(), ", "))
	}

	stateDir, err := state.Dir(opts.StateDir)
	if err != nil {
		return nil, err
	}
	placement, err := resolvePlacement(def)
	if err != nil {
		return nil, err
	}
	workspace := opts.Workspace
	if workspace == "" {
		workspace = def.Workspace
	}
	if workspace == "" {
		workspace = filepath.Join("workspaces", state.Sanitize(def.Name))
	}
	if !filepath.IsAbs(workspace) {
		workspace = filepath.Join(stateDir, workspace)
	}

	// The tool plane's socket is part of the projection: the harness config has
	// to name the exact socket the ingress will bind. It lives in the temp
	// directory, not the state directory, because Unix socket paths are capped
	// at ~100 bytes and state paths are user-chosen; the socket is ephemeral,
	// while everything durable already lives under stateDir.
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve executable: %w", err)
	}
	socketPath := filepath.Join(os.TempDir(), fmt.Sprintf("lipstick-%d-%d.sock", os.Getpid(), time.Now().UnixNano()%1_000_000))

	var (
		mcpServers []binder.MCPServer
		mcpln      net.Listener
		mcpPort    int
		mcpToken   string
	)
	if placement.kind != agent.PlacementSSH {
		mcpServers = []binder.MCPServer{{
			Name:    "lipstick",
			Command: exe,
			Args:    []string{"mcp", "--stdio", "--upstream", socketPath},
		}}
	} else {
		// The remote engine cannot reach a Unix socket. Serve the registry
		// over loopback HTTP; the ssh wrapper forwards the same port back.
		ln, lerr := mcpingress.ListenTCP("127.0.0.1:0")
		if lerr != nil {
			return nil, fmt.Errorf("remote placement: mcp listener: %w", lerr)
		}
		mcpln = ln
		addr, ok := ln.Addr().(*net.TCPAddr)
		if !ok {
			_ = ln.Close()
			return nil, fmt.Errorf("remote placement: mcp listener has non-TCP address %T", ln.Addr())
		}
		mcpPort = addr.Port
		mcpToken = randomToken()
		url := fmt.Sprintf("http://127.0.0.1:%d/mcp", mcpPort)
		mcpServers = []binder.MCPServer{{
			Name:     "lipstick",
			URL:      url,
			Headers:  map[string]string{"Authorization": "Bearer " + mcpToken},
			TokenEnv: "LIPSTICK_MCP_TOKEN",
		}}
	}
	plan, err := binder.Bind(def.Dir, snap, profile,
		binder.WithStrictIsolation(def.IsStrict()),
		// The definition's approval posture is translated by the engine
		// profile, not by a driver branch.
		binder.WithApprovals(string(def.ApprovalsMode())),
		binder.WithMCPServers(mcpServers),
	)
	if err != nil {
		return nil, err
	}

	return &Prepared{
		Def:         def,
		Harness:     harnessName,
		Snapshot:    snap,
		Profile:     profile,
		StateDir:    stateDir,
		Workspace:   workspace,
		Plan:        plan,
		SocketPath:  socketPath,
		MCPServers:  mcpServers,
		Placement:   placement,
		MCPListener: mcpln,
		MCPPort:     mcpPort,
		MCPToken:    mcpToken,
	}, nil
}

// Project answers what a run would do without writing the workspace, starting
// a process or touching the state database. It still resolves the sandbox so a
// dry run reports "this would not be enforceable" instead of looking healthy.
func Project(ctx context.Context, opts Options) (Projection, error) {
	p, err := Prepare(opts)
	if err != nil {
		return Projection{}, err
	}
	defer p.Close()
	proj := p.Projection()
	// Resolving the sandbox here means a dry run reports "this would not be
	// enforceable" instead of looking healthy and failing at spawn time.
	setup, err := resolveSandbox(ctx, p.Def, p.Workspace, p.Harness)
	if err != nil {
		return Projection{}, err
	}
	setup, err = applyPlacement(ctx, setup, p.Def, p.Workspace, remoteOptions{TunnelPort: p.MCPPort, Token: p.MCPToken})
	if err != nil {
		setup.Close()
		return Projection{}, err
	}
	defer setup.Close()
	proj.SandboxNotice = setup.notice
	return proj, nil
}

// Projection is the read-only view of a prepared run.
func (p *Prepared) Projection() Projection {
	return Projection{
		Definition:     p.Def,
		Harness:        p.Harness,
		Workspace:      p.Workspace,
		SnapshotDigest: p.Snapshot.Digest,
		Files:          p.Plan.Files,
		Args:           p.Plan.Args,
		Report:         p.Plan.Report,
	}
}

// Start performs the run up to an accepted first turn. The caller reads Events
// and answers approvals through Resolve; every failure after this point that is
// not part of the turn belongs to the harness (it arrives as an error event).
//
// Partial failures unwind in reverse order: a run that cannot start its harness
// must not leave a memory store, a tool socket or a database open.

// Close releases the remote ingress listener if Start never took it.
func (p *Prepared) Close() {
	if p == nil || p.MCPListener == nil {
		return
	}
	_ = p.MCPListener.Close()
	p.MCPListener = nil
}

func randomToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "token-fallback"
	}
	return hex.EncodeToString(b[:])
}
