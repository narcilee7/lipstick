package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/assembly"
	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/harness/claude"
	"github.com/lipstick-dev/lipstick/harness/codex"
	"github.com/lipstick-dev/lipstick/harness/fake"
	"github.com/lipstick-dev/lipstick/harness/pi"
	"github.com/lipstick-dev/lipstick/host"
	"github.com/lipstick-dev/lipstick/memory"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/resource"
	"github.com/lipstick-dev/lipstick/resource/binder"
	"github.com/lipstick-dev/lipstick/storage/sqlite"
)

// runInput is everything `lipstick run` needs, separated from flags so the
// end-to-end path is testable without a process.
type runInput struct {
	AgentDir  string
	Harness   string // overrides the definition
	Binary    string // harness binary path
	StateDir  string
	SessionID string // resume an existing session
	Workspace string // overrides the definition's workspace
	Prompt    string
	NoPersist bool
	DryRun    bool
}

// runner carries the streams, which is what makes the CLI testable.
type runner struct {
	Out io.Writer
	Err io.Writer
	In  io.Reader
}

// run is the end-to-end path: definition → resource projection → workspace →
// host session → turn → durable events.
func (r runner) run(ctx context.Context, in runInput) (string, error) {
	def, err := agent.Load(in.AgentDir)
	if err != nil {
		return "", err
	}
	harnessName := def.Harness
	if in.Harness != "" {
		harnessName = in.Harness
	}

	// Resources: the canonical snapshot, then the engine-specific projection.
	snap, err := resource.Load(def.Dir)
	if err != nil {
		return "", err
	}
	profile, ok := binder.ProfileFor(harnessName)
	if !ok {
		return "", fmt.Errorf("unknown harness %q (known: %s)", harnessName, strings.Join(knownHarnesses(), ", "))
	}
	stateDir, err := resolveStateDir(in.StateDir)
	if err != nil {
		return "", err
	}
	workspace := in.Workspace
	if workspace == "" {
		workspace = def.Workspace
	}
	if workspace == "" {
		workspace = filepath.Join("workspaces", sanitize(def.Name))
	}
	if !filepath.IsAbs(workspace) {
		workspace = filepath.Join(stateDir, workspace)
	}
	if werr := os.MkdirAll(workspace, 0o755); werr != nil {
		return "", fmt.Errorf("create workspace: %w", werr)
	}

	// The sandbox wraps the harness process, so it must be resolved before
	// anything is spawned and refused loudly when unavailable.
	wrap, closeSandbox, err := resolveSandbox(ctx, def, workspace, r.Err)
	if err != nil {
		return "", err
	}
	defer closeSandbox()

	// The tool plane's socket is part of the projection: the harness config
	// has to name the exact socket the ingress will bind. It lives in the
	// temp directory, not the state directory, because Unix socket paths are
	// capped at ~100 bytes and state paths are user-chosen; the socket is
	// ephemeral, while everything durable already lives under stateDir.
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable: %w", err)
	}
	socketPath := filepath.Join(os.TempDir(), fmt.Sprintf("lipstick-%d-%d.sock", os.Getpid(), time.Now().UnixNano()%1_000_000))
	mcpServers := []binder.MCPServer{{
		Name:    "lipstick",
		Command: exe,
		Args:    []string{"mcp", "--stdio", "--upstream", socketPath},
	}}

	plan, err := binder.Bind(def.Dir, snap, profile,
		binder.WithStrictIsolation(def.IsStrict()),
		binder.WithMCPServers(mcpServers),
	)
	if err != nil {
		return "", err
	}

	// Dry-run describes the plan without touching the workspace: writing the
	// projection is the first side effect of a real run.
	if in.DryRun {
		return "", r.describe(in, workspace, harnessName, snap.Digest, plan)
	}
	if werr := binder.Write(workspace, plan); werr != nil {
		return "", werr
	}

	// The report goes to stderr before anything runs: a user choosing an
	// engine must see what this engine cannot carry.
	if !plan.Report.Empty() {
		fmt.Fprintln(r.Err, plan.Report.String())
	}

	// Start the ingress before the harness: a harness that connects before
	// the socket exists reports "MCP unavailable" and silently loses its
	// tools.
	plane, err := startToolPlane(ctx, workspace, socketPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = plane.Close(context.Background()) }()

	provider, err := newProvider(harnessName, in.Binary)
	if err != nil {
		return "", err
	}

	// Memory is a file contract bound to the workspace: materialize the
	// durable scope in, capture what the agent wrote back out. It is also the
	// source the per-turn context provider retrieves from, so continuity and
	// retrieval come from the same store instead of two half-loops.
	memStore, err := memory.Open(filepath.Join(stateDir, "memory", sanitize(def.Name)))
	if err != nil {
		return "", err
	}
	// Adopt anything already in the workspace before overwriting it: the
	// workspace is persistent, and edits from the previous run are the
	// newest truth.
	if _, err := memStore.Capture(ctx, workspace); err != nil {
		return "", err
	}
	if err := memStore.Materialize(ctx, workspace); err != nil {
		return "", err
	}

	var (
		store  host.Config
		closer func() error
	)
	store.Provider = provider
	store.AgentInstanceID = def.Name
	store.WorkDir = workspace
	store.Env = def.Env
	// Definition-level engine arguments (--bare, --append-system-prompt, ...)
	// belong to the harness process: Pi and Codex run one process for every
	// session, so they cannot vary per session.
	store.Args = plan.Args
	store.Model = def.Model
	store.Wrap = wrap
	store.Assembler = assembly.New(memory.NewProvider(memStore)).WithBudget(assembly.DefaultBudget)
	store.Recorder = memory.NewRecorder(memStore)

	var db *sqlite.DB
	if !in.NoPersist {
		db, err = sqlite.Open(filepath.Join(stateDir, "lipstick.db"))
		if err != nil {
			return "", err
		}
		store.Store = db.Store()
		store.EventLog = db.EventLog()
		closer = db.Close
	}
	if closer != nil {
		defer func() { _ = closer() }()
	}

	h, err := host.New(store)
	if err != nil {
		return "", err
	}
	if serr := h.Start(ctx); serr != nil {
		return "", serr
	}
	defer func() { _ = h.Close(context.Background()) }()

	spec := harness.SessionSpec{
		WorkDir:         workspace,
		Env:             def.Env,
		Args:            plan.Args,
		SystemPrompt:    plan.SystemPrompt,
		ResourcesDigest: snap.Digest,
	}
	sess, err := h.OpenSession(ctx, host.SessionOptions{
		ID:               in.SessionID,
		Name:             def.Name,
		Provider:         harnessName,
		Model:            def.Model,
		Spec:             spec,
		DefinitionDigest: def.Digest(),
	})
	if err != nil {
		return "", err
	}
	if in.SessionID != "" {
		fmt.Fprintf(r.Err, "resuming session %s\n", sess.ID())
	}

	events := h.Subscribe()
	defer h.Unsubscribe(events)

	if err := sess.Submit(protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: in.Prompt}},
	}}}); err != nil {
		return "", err
	}

	if err := r.pump(ctx, h, sess, events, def); err != nil {
		return sess.ID(), err
	}
	// The agent's own file writes are the memory it chose to keep; capture
	// them so the next run starts where this one ended.
	if _, err := memStore.Capture(ctx, workspace); err != nil {
		return sess.ID(), fmt.Errorf("capture memory: %w", err)
	}
	return sess.ID(), nil
}

// describe prints what a run would do: the files, the argv and the losses. It
// is the `doctor` half of the binder: a user can inspect an engine's projection
// without letting it touch anything.
func (r runner) describe(in runInput, workspace, harnessName, snapshotDigest string, plan binder.Plan) error {
	fmt.Fprintf(r.Out, "harness:   %s\nworkspace: %s\nsnapshot:  %s\n", harnessName, workspace, snapshotDigest)
	if len(plan.Args) > 0 {
		fmt.Fprintf(r.Out, "args:      %s\n", strings.Join(plan.Args, " "))
	}
	fmt.Fprintln(r.Out, "files:")
	for _, f := range plan.Files {
		fmt.Fprintf(r.Out, "  %s (%d bytes)\n", f.RelPath, len(f.Content))
	}
	if plan.Report.Empty() {
		fmt.Fprintln(r.Out, "losses:    none")
	} else {
		fmt.Fprintln(r.Out, plan.Report.String())
	}
	return nil
}

// pump renders the session's event stream until the turn completes, answering
// approvals as they arrive.
func (r runner) pump(ctx context.Context, h *host.Host, sess *host.Session, events <-chan protocol.Event, def agent.Definition) error {
	reader := bufio.NewReader(r.In)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			switch ev.Type {
			case protocol.EventTextDelta:
				if p, ok := ev.Payload.(protocol.TextDeltaPayload); ok {
					fmt.Fprint(r.Out, p.Delta)
				}
			case protocol.EventThoughtDelta:
				// Reasoning streams are not part of the answer; keep the
				// transcript clean unless the terminal asks for them.
			case protocol.EventApprovalRequest:
				req, _ := ev.Payload.(protocol.ApprovalRequestPayload)
				r.answerApproval(ctx, h, sess, def, reader, req)
			case protocol.EventTurnCompleted:
				fmt.Fprintln(r.Out)
				return nil
			case protocol.EventError:
				if p, ok := ev.Payload.(protocol.ErrorPayload); ok {
					return fmt.Errorf("run failed: %s", p.Message)
				}
				return errors.New("run failed")
			}
		}
	}
}

// answerApproval applies the definition's boundary and asks the human otherwise.
func (r runner) answerApproval(ctx context.Context, h *host.Host, sess *host.Session, def agent.Definition, reader *bufio.Reader, req protocol.ApprovalRequestPayload) {
	var decision protocol.ApprovalDecision
	switch def.ApprovalsMode() {
	case agent.ApprovalsAllow:
		decision = protocol.DecisionAllowOnce
	case agent.ApprovalsDeny:
		decision = protocol.DecisionDeny
	default:
		fmt.Fprintf(r.Err, "\napproval required: %s\nallow? [y]es / [a]lways / [N]o: ", req.Title)
		line, _ := reader.ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			decision = protocol.DecisionAllowOnce
		case "a", "always":
			decision = protocol.DecisionAllowSession
		default:
			decision = protocol.DecisionDeny
		}
	}
	if err := h.Resolve(ctx, sess.ID(), req.ApprovalID, decision, "terminal"); err != nil {
		fmt.Fprintf(r.Err, "resolve approval: %v\n", err)
	}
}

// knownHarnesses lists the engines with a placement profile, for error messages.
func knownHarnesses() []string {
	profiles := binder.Profiles()
	out := make([]string, 0, len(profiles))
	for name := range profiles {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// newProvider builds the driver for an engine.
func newProvider(name, binary string) (harness.Provider, error) {
	switch name {
	case "fake":
		return fake.New(), nil
	case "pi":
		return pi.New(pi.Options{Path: binary}), nil
	case "claude":
		return claude.New(claude.Options{Path: binary}), nil
	case "codex":
		return codex.New(codex.Options{Path: binary}), nil
	default:
		return nil, fmt.Errorf("unknown harness %q (known: %s)", name, strings.Join(knownHarnesses(), ", "))
	}
}

// resolveStateDir is where sessions, workspaces and the database live.
func resolveStateDir(flag string) (string, error) {
	dir := flag
	if dir == "" {
		if env := os.Getenv("LIPSTICK_STATE"); env != "" {
			dir = env
		} else {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("resolve state dir: %w", err)
			}
			dir = filepath.Join(home, ".lipstick")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("state dir: %w", err)
	}
	return dir, nil
}

func sanitize(s string) string {
	out := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		default:
			return '-'
		}
	}, s)
	if out == "" {
		return "agent"
	}
	return out
}

func newRunCmd() *cobra.Command {
	var in runInput
	cmd := &cobra.Command{
		Use:   "run <prompt>",
		Short: "Run one turn of an agent and print the answer",
		Long: "Projects the agent's definition onto the selected harness, opens (or resumes)\n" +
			"a session, and relays the turn. Everything durable is written to the state\n" +
			"directory, so `lipstick sessions` can replay it later.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			in.Prompt = strings.Join(args, " ")
			if in.Prompt == "" {
				data, err := io.ReadAll(cmd.InOrStdin())
				if err != nil {
					return err
				}
				in.Prompt = strings.TrimSpace(string(data))
			}
			if in.Prompt == "" {
				return errors.New("prompt is required (as argument or stdin)")
			}
			r := runner{Out: cmd.OutOrStdout(), Err: cmd.ErrOrStderr(), In: cmd.InOrStdin()}
			sessionID, err := r.run(cmd.Context(), in)
			if err != nil {
				return err
			}
			return printSessionHint(cmd.OutOrStdout(), sessionID)
		},
	}
	cmd.Flags().StringVar(&in.AgentDir, "agent", "", "agent definition directory (required)")
	cmd.Flags().StringVar(&in.Harness, "harness", "", "override the definition's harness")
	cmd.Flags().StringVar(&in.Binary, "binary", "", "harness binary path")
	cmd.Flags().StringVar(&in.StateDir, "state", "", "state directory (default $LIPSTICK_STATE or ~/.lipstick)")
	cmd.Flags().StringVar(&in.SessionID, "session", "", "resume this session id")
	cmd.Flags().StringVar(&in.Workspace, "workspace", "", "override the workspace directory")
	cmd.Flags().BoolVar(&in.NoPersist, "no-persist", false, "do not write sessions or events to disk")
	cmd.Flags().BoolVar(&in.DryRun, "dry-run", false, "print the projection (files, args, losses) and exit")
	_ = cmd.MarkFlagRequired("agent")
	return cmd
}

func printSessionHint(w io.Writer, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	_, err := fmt.Fprintf(w, "\nsession: %s\n", sessionID)
	return err
}

func newSessionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sessions",
		Short: "Inspect recorded sessions",
	}
	cmd.AddCommand(newSessionsListCmd(), newSessionsShowCmd())
	return cmd
}

func newSessionsListCmd() *cobra.Command {
	var agentDir, stateDir string
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List sessions for an agent",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			def, err := agent.Load(agentDir)
			if err != nil {
				return err
			}
			db, err := openStateDB(stateDir)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			sessions, err := db.Store().Sessions().ListByInstance(cmd.Context(), def.Name)
			if err != nil {
				return err
			}
			for _, s := range sessions {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", s.ID, s.Model, s.UpdatedAt.Format(time.RFC3339))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&agentDir, "agent", "", "agent definition directory (required)")
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory")
	_ = cmd.MarkFlagRequired("agent")
	return cmd
}

func newSessionsShowCmd() *cobra.Command {
	var stateDir string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <session-id>",
		Short: "Replay a session's durable events",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := openStateDB(stateDir)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			events, err := db.EventLog().Read(cmd.Context(), args[0], 0, 0)
			if err != nil {
				return err
			}
			if len(events) == 0 {
				return fmt.Errorf("session %s has no durable events", args[0])
			}
			for _, ev := range events {
				if asJSON {
					data, err := json.Marshal(ev)
					if err != nil {
						return err
					}
					fmt.Fprintln(cmd.OutOrStdout(), string(data))
					continue
				}
				seq := int64(0)
				if ev.Seq != nil {
					seq = *ev.Seq
				}
				fmt.Fprintf(cmd.OutOrStdout(), "#%d %s %s\n", seq, ev.Type, summarize(ev))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print raw events as JSON")
	return cmd
}

// summarize renders one event for humans.
func summarize(ev protocol.Event) string {
	switch p := ev.Payload.(type) {
	case *protocol.TextDeltaPayload:
		return p.Delta
	case *protocol.SystemInitPayload:
		return fmt.Sprintf("harness=%s model=%s", p.Harness, p.Model)
	case *protocol.AgentMessagePayload:
		return p.Text
	case *protocol.TurnCompletedPayload:
		return "stop=" + p.StopReason
	case *protocol.ApprovalRequestPayload:
		return p.ApprovalID + " " + p.Title
	case *protocol.ApprovalResolvedPayload:
		return p.ApprovalID + " " + string(p.Decision)
	case *protocol.ErrorPayload:
		return p.Message
	default:
		return ""
	}
}

func openStateDB(flag string) (*sqlite.DB, error) {
	stateDir, err := resolveStateDir(flag)
	if err != nil {
		return nil, err
	}
	return sqlite.Open(filepath.Join(stateDir, "lipstick.db"))
}
