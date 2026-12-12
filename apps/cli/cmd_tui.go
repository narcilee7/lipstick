package main

// The TUI is the interactive surface of the same pipeline `run` uses: the
// command only wires the pipeline session into the component shell. All agent
// behavior stays in pipeline; all rendering stays in components.

import (
	"context"
	"errors"
	"fmt"
	"os/signal"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/apps/cli/internal/pipeline"
	"github.com/lipstick-dev/lipstick/components/tui"
	"github.com/lipstick-dev/lipstick/protocol"
)

// tuiController adapts a pipeline session to the component shell's Controller.
// The shell identifies sessions by id; a pipeline Session already is one, so
// the id arguments are redundant here.
type tuiController struct{ sess *pipeline.Session }

// The shell's Controller is satisfied structurally; the assertion makes the
// dependency visible and fails at compile time if either side drifts.
var _ tui.Controller = tuiController{}

func (c tuiController) Submit(ctx context.Context, _ string, in protocol.Input) error {
	return c.sess.Submit(ctx, in)
}

func (c tuiController) Interrupt(ctx context.Context, _ string) error {
	return c.sess.Interrupt(ctx)
}

func (c tuiController) Resolve(ctx context.Context, _, approvalID string, d protocol.ApprovalDecision, reason string) error {
	return c.sess.Resolve(ctx, approvalID, d, reason)
}

// fullScreen sets the alt-screen flag on every frame. The components do not
// decide screen mode; that is a surface-level choice made here.
type fullScreen struct{ app *tui.App }

func (f fullScreen) Init() tea.Cmd { return f.app.Init() }

func (f fullScreen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	model, cmd := f.app.Update(msg)
	app, ok := model.(*tui.App)
	if !ok {
		return f, cmd
	}
	f.app = app
	return f, cmd
}

func (f fullScreen) View() tea.View {
	v := f.app.View()
	v.AltScreen = true
	return v
}

func newTUICmd() *cobra.Command {
	var (
		agentDir  string
		harness   string
		binary    string
		stateDir  string
		sessionID string
		workspace string
	)
	cmd := &cobra.Command{
		Use:   "tui",
		Short: "Talk to an agent in a full-screen terminal",
		Long: "Opens a session and drives the reusable component shell: transcript, composer,\n" +
			"status bar and approval panel. The run pipeline is the same one `lipstick run`\n" +
			"uses; this command only renders it and forwards intent.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			opts := pipeline.Options{
				AgentDir:  agentDir,
				Harness:   harness,
				Binary:    binary,
				StateDir:  stateDir,
				SessionID: sessionID,
				Workspace: workspace,
				Version:   version,
			}
			prep, err := pipeline.Prepare(opts)
			if err != nil {
				return err
			}
			proj := prep.Projection()

			sess, err := pipeline.Start(ctx, prep, opts)
			if err != nil {
				return err
			}
			defer func() { _ = sess.Close(context.Background()) }()

			// Before the screen is taken over: a lossy engine and an active
			// sandbox are facts the user should not have to discover later.
			// `run --dry-run` remains the detailed doctor surface.
			if !proj.Report.Empty() {
				fmt.Fprintln(cmd.ErrOrStderr(), proj.Report.String())
			}
			if sess.SandboxNotice != "" {
				fmt.Fprintln(cmd.ErrOrStderr(), sess.SandboxNotice)
			}
			if sess.Resumed {
				fmt.Fprintf(cmd.ErrOrStderr(), "resuming session %s\n", sess.ID)
			}

			app := tui.New(tui.Config{
				Controller:  tuiController{sess: sess},
				Events:      sess.Events,
				SessionID:   sess.ID,
				Harness:     proj.Harness,
				Model:       proj.Definition.Model,
				Placeholder: "message " + proj.Definition.Name + "…",
			})

			p := tea.NewProgram(fullScreen{app: app},
				tea.WithContext(ctx),
				tea.WithInput(cmd.InOrStdin()),
				tea.WithOutput(cmd.OutOrStdout()),
			)
			if _, err := p.Run(); err != nil && !errors.Is(err, context.Canceled) {
				return err
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&agentDir, "agent", "", "agent definition directory (required)")
	cmd.Flags().StringVar(&harness, "harness", "", "override the definition's harness")
	cmd.Flags().StringVar(&binary, "binary", "", "harness binary path")
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory (default $LIPSTICK_STATE or ~/.lipstick)")
	cmd.Flags().StringVar(&sessionID, "session", "", "resume this session id")
	cmd.Flags().StringVar(&workspace, "workspace", "", "override the workspace directory")
	_ = cmd.MarkFlagRequired("agent")
	return cmd
}
