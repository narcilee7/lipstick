package compose

// Session lifecycle: preparing is pure (compose.go); starting and closing is
// where resources appear. Every closer is registered in acquisition order and
// released in reverse, so a failed start cannot leak a socket, a database or a
// sandbox backend.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/assembly"
	"github.com/lipstick-dev/lipstick/credential"
	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/host"
	"github.com/lipstick-dev/lipstick/memory"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/redact"
	"github.com/lipstick-dev/lipstick/resource"
	"github.com/lipstick-dev/lipstick/resource/binder"
	"github.com/lipstick-dev/lipstick/state"
	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/sqlite"
)

type Session struct {
	ID            string
	Definition    agent.Definition
	Report        resource.Report
	Resumed       bool
	SandboxNotice string
	Events        <-chan protocol.Event

	host      *host.Host
	sess      *host.Session
	workspace string
	mem       *memory.Store

	closeOnce sync.Once
	closers   []func() error
	closeErr  error
}

// Prepared is everything decided before any side effect: the definition, the
// projection plan and where it lands. Project and Start share it so "what would
// happen" and "what happened" cannot drift — and so the loss report can be
// printed before a run that later fails to spawn.

// resolveSessionID returns the requested id or a fresh one.
//
// The prefix mirrors the host's own id shape, so a session started by the
// pipeline and one started through a long-lived surface look alike in the log.
func resolveSessionID(requested string) (string, error) {
	if requested != "" {
		return requested, nil
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate session id: %w", err)
	}
	return "s-" + hex.EncodeToString(b[:]), nil
}

func Start(ctx context.Context, p *Prepared, opts Options) (sess *Session, err error) {
	if mkdirErr := os.MkdirAll(p.Workspace, 0o755); mkdirErr != nil {
		return nil, fmt.Errorf("create workspace: %w", mkdirErr)
	}

	setup, err := resolveSandbox(ctx, p.Def, p.Workspace, p.Harness)
	if err != nil {
		return nil, err
	}
	setup, err = applyPlacement(ctx, setup, p.Def, p.Workspace, remoteOptions{TunnelPort: p.MCPPort, Token: p.MCPToken})
	if err != nil {
		setup.Close()
		return nil, err
	}
	var closers []func() error
	defer func() {
		if err == nil {
			return
		}
		for i := len(closers) - 1; i >= 0; i-- {
			_ = closers[i]()
		}
	}()
	closers = append(closers, func() error { setup.Close(); return nil })
	closers = append(closers, func() error { p.Close(); return nil })

	if werr := binder.Write(p.Workspace, p.Plan); werr != nil {
		return nil, werr
	}
	remote := setup.remote
	if remote {
		// The engine's world is the remote workspace; project there too.
		if perr := projectRemote(ctx, p.Placement.ssh, p.Plan); perr != nil {
			return nil, perr
		}
	}

	// One broker is shared by the driver's decision path and by every surface
	// that answers through Session.Resolve.
	broker := host.NewBroker()
	provider := opts.Provider
	if provider == nil {
		provider, err = newProvider(p.Harness, opts.Binary, approvalEngine(p.Def, broker))
	}
	if err != nil {
		return nil, err
	}

	// Memory is a file contract bound to the workspace: materialize the durable
	// scope in, capture what the agent wrote back out. It is also the source
	// the per-turn context provider retrieves from, so continuity and retrieval
	// come from the same store instead of two half-loops.
	// Secrets are resolved here, at the boundary where the definition becomes
	// a running process: the definition holds references, never values, and
	// the digest therefore does not change when a token rotates.
	secrets := opts.Credentials
	if secrets == nil {
		secrets, err = credential.Open(p.StateDir)
		if err != nil {
			return nil, err
		}
	}
	// An OAuth document in the store refreshes before the value is injected.
	// A plain string is returned unchanged.
	secrets = credential.WithOAuth(secrets, nil)
	// The redaction policy, created before anything resolves a secret: it holds
	// the values this run must never write down. A shared one (the daemon) also
	// covers the gateway's audit trail.
	red := opts.Redactor
	if red == nil {
		red = redact.New()
	}
	agentEnv, agentSecrets, err := credential.ResolveTracked(ctx, p.Def.Env, secrets)
	if err != nil {
		return nil, fmt.Errorf("agent env: %w", err)
	}
	registerSecrets(red, agentSecrets)

	memStore := opts.Memory
	if memStore == nil {
		memStore, err = memory.Open(filepath.Join(p.StateDir, "memory", state.Sanitize(p.Def.Name)))
		if err != nil {
			return nil, err
		}
	}
	if !remote {
		// Adopt anything already in the workspace before overwriting it: the
		// workspace is persistent, and edits from the previous run are the
		// newest truth.
		if _, cerr := memStore.Capture(ctx, p.Workspace); cerr != nil {
			return nil, cerr
		}
		if merr := memStore.Materialize(ctx, p.Workspace); merr != nil {
			return nil, merr
		}
	} else {
		setup.notice += "; remote placement: memory files are not materialized on the remote host (per-turn context still applies)"
	}

	cfg := host.Config{
		Provider:        provider,
		Redactor:        red,
		Approvals:       broker,
		AgentInstanceID: p.Def.Name,
		WorkDir:         p.Workspace,
		Env:             agentEnv,
		// Definition-level engine arguments (--bare, --append-system-prompt,
		// ...) belong to the harness process: Pi and Codex run one process for
		// every session, so they cannot vary per session.
		Args:      p.Plan.Args,
		Model:     p.Def.Model,
		Wrap:      setup.wrap,
		Assembler: assembly.New(memory.NewProvider(memStore)).WithBudget(assembly.DefaultBudget),
	}
	if p.Def.Budget != nil {
		cfg.SessionTokenLimit = p.Def.Budget.SessionTokens
		cfg.DailyTokenLimit = p.Def.Budget.DailyTokens
		cfg.AddDaily = dailyAdder(p.StateDir, p.Def.Name)
	}
	if !opts.NoRecord {
		cfg.Recorder = memory.NewRecorder(memStore)
	}

	// Storage is resolved before the tool plane: delegation records the
	// external agent's events, so the log has to exist first.
	var eventLog storage.EventLog
	switch {
	case opts.Registry != nil && opts.EventLog != nil:
		// Injected by a long-lived surface: one database shared by every
		// session, closed by the owner, not by a session.
		cfg.Store = opts.Registry
		cfg.EventLog = opts.EventLog
		eventLog = opts.EventLog
	case !opts.NoPersist:
		db, openErr := sqlite.Open(state.DBPath(p.StateDir))
		if openErr != nil {
			return nil, openErr
		}
		cfg.Store = db.Store()
		cfg.EventLog = db.EventLog()
		eventLog = db.EventLog()
		closers = append(closers, db.Close)
	}

	// The session id is decided here rather than by the host, because the tool
	// plane needs it: a delegated subtask is recorded under
	// "<parent>#delegate-N", and without the parent it would be an orphan.
	sessionID, err := resolveSessionID(opts.SessionID)
	if err != nil {
		return nil, err
	}

	// The tool plane starts before the host exists. Connector approvals publish
	// onto the host bus, so the publisher is bound once the host is up and
	// before the harness can call a tool.
	pub := &eventPublisher{}
	// Start the ingress before the harness: a harness that connects before the
	// socket exists reports "MCP unavailable" and silently loses its tools.
	plane, err := startToolPlane(ctx, p.Def, p.Workspace, p.SocketPath, opts.Version, secrets, red, planeTransport{
		HTTPListener: p.MCPListener,
		Token:        p.MCPToken,
	}, connectorGuard(p.Def, broker, pub, sessionID), delegateConfig{
		Command:       opts.DelegateAgent,
		Events:        eventLog,
		ParentSession: sessionID,
		Workspace:     p.Workspace,
	})
	if err != nil {
		return nil, err
	}
	// The plane owns the remote listener from here; the Prepared must not
	// close it again.
	p.MCPListener = nil
	closers = append(closers, func() error { return plane.Close(context.Background()) })

	h, err := host.New(cfg)
	if err != nil {
		return nil, err
	}
	if herr := h.Start(ctx); herr != nil {
		return nil, herr
	}
	closers = append(closers, func() error { return h.Close(context.Background()) })
	pub.bind(h.Record)
	events := h.Subscribe()
	closers = append(closers, func() error { h.Unsubscribe(events); return nil })

	spec := harness.SessionSpec{
		WorkDir:         p.Workspace,
		Env:             agentEnv,
		Args:            p.Plan.Args,
		SystemPrompt:    p.Plan.SystemPrompt,
		ResourcesDigest: p.Snapshot.Digest,
		Sandbox:         setup.engine,
	}
	s, err := h.OpenSession(ctx, host.SessionOptions{
		ID:               sessionID,
		Name:             p.Def.Name,
		Provider:         p.Harness,
		Model:            p.Def.Model,
		Spec:             spec,
		DefinitionDigest: p.Def.Digest(),
	})
	if err != nil {
		return nil, err
	}
	for _, c := range p.Def.Connectors {
		h.Record(boundConnectorEvent(sessionID, c))
	}

	// An empty prompt opens an interactive session (TUI): the surface submits
	// turns itself. A batch run keeps its first turn here.
	if opts.Prompt != "" {
		if serr := s.Submit(protocol.Input{Messages: []protocol.Message{{
			Role:    "user",
			Content: []protocol.Block{{Type: protocol.BlockText, Text: opts.Prompt}},
		}}}); serr != nil {
			return nil, serr
		}
	}

	return &Session{
		ID:            s.ID(),
		Definition:    p.Def,
		Report:        p.Plan.Report,
		Resumed:       opts.SessionID != "",
		SandboxNotice: setup.notice,
		Events:        events,
		host:          h,
		sess:          s,
		workspace:     p.Workspace,
		mem:           memStore,
		closers:       closers,
	}, nil
}

// StartNew prepares and starts in one call, for surfaces that do not need to
// inspect the projection first.
func StartNew(ctx context.Context, opts Options) (*Session, error) {
	p, err := Prepare(opts)
	if err != nil {
		return nil, err
	}
	return Start(ctx, p, opts)
}

// Busy reports whether a turn is running.
func (s *Session) Busy() bool { return s.sess.Busy() }

// Queued reports how many turns are waiting behind the active one.
func (s *Session) Queued() int { return s.sess.Queued() }

// Submit sends one user turn to the session. Interactive surfaces call this
// for every message; a batch run called it once at Start.
func (s *Session) Submit(_ context.Context, in protocol.Input) error { return s.sess.Submit(in) }

// Interrupt stops the active turn and drops queued ones.
func (s *Session) Interrupt(ctx context.Context) error { return s.sess.Interrupt(ctx) }

// Resolve answers one pending approval on this run's session.
func (s *Session) Resolve(ctx context.Context, approvalID string, decision protocol.ApprovalDecision, reason string) error {
	return s.host.Resolve(ctx, s.ID, approvalID, decision, reason)
}

// Close captures the agent's file writes back into its durable memory and then
// releases everything the run opened, in reverse order. It is idempotent; the
// first error is joined with the rest so a capture failure does not hide a
// shutdown failure.
func (s *Session) Close(ctx context.Context) error {
	s.closeOnce.Do(func() {
		var errs []error
		if s.mem != nil && s.workspace != "" {
			if _, err := s.mem.Capture(ctx, s.workspace); err != nil {
				errs = append(errs, fmt.Errorf("capture memory: %w", err))
			}
		}
		for i := len(s.closers) - 1; i >= 0; i-- {
			if err := s.closers[i](); err != nil {
				errs = append(errs, err)
			}
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

// Abort stops the active turn the way a signal does.
//
// The interrupt alone is not enough: a stopped run that leaves no record looks
// identical in the event log to a run that is still going (found by pressing
// Ctrl-C during `lipstick run` — the log ended at a tool_call, with no
// turn_completed, no session_state, nothing). So the reason is recorded
// durably, before the engine's own final frames arrive, and reads as
// "abort requested; here is how the engine ended it".
//
// Close still runs afterwards and captures memory as usual: aborting must not
// also mean losing the turn.
func (s *Session) Abort(ctx context.Context, reason string) error {
	if s == nil || s.sess == nil {
		return nil
	}
	busy := s.sess.Busy()
	err := s.sess.Interrupt(ctx)
	if busy && s.host != nil {
		s.host.Record(protocol.Event{
			SessionID: s.ID,
			Type:      protocol.EventSessionState,
			Payload: protocol.SessionStatePayload{
				Kind:   protocol.SessionAborted,
				Detail: reason,
			},
		})
	}
	return err
}
