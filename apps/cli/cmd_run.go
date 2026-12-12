package main

// The run command is only argument parsing and presentation. What a run *is*
// lives in compose so a daemon can compose the same thing without a
// terminal; what a run *looks like* lives in render.go.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/compose"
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
	// DelegateAgent is an external ACP agent exposed to this agent as the
	// delegate_task tool.
	DelegateAgent []string
}

// runner carries the streams, which is what makes the command testable.
type runner struct {
	Out io.Writer
	Err io.Writer
	In  io.Reader
	// interrupted explains a cancelled context in the durable record. Nil means
	// "the caller stopped us", which is the truth for anything that is not a
	// signal (a test, a parent context expiring).
	interrupted func() string
}

func (in runInput) options() compose.Options {
	return compose.Options{
		AgentDir:      in.AgentDir,
		Harness:       in.Harness,
		Binary:        in.Binary,
		StateDir:      in.StateDir,
		SessionID:     in.SessionID,
		Workspace:     in.Workspace,
		Prompt:        in.Prompt,
		NoPersist:     in.NoPersist,
		Version:       version,
		DelegateAgent: in.DelegateAgent,
	}
}

// run is the command's whole path: prepare, announce what the engine cannot
// carry, start the pipeline, render the turn, close.
func (r runner) run(ctx context.Context, in runInput) (sid string, err error) {
	opts := in.options()
	prep, err := compose.Prepare(opts)
	if err != nil {
		return "", err
	}
	proj := prep.Projection()

	// Dry-run describes the plan without writing the workspace: writing the
	// projection is the first side effect of a real run.
	if in.DryRun {
		return "", r.describe(proj)
	}

	// The report goes to stderr before anything runs: a user choosing an
	// engine must see what this engine cannot carry, even if the run then
	// fails to spawn.
	if !proj.Report.Empty() {
		fmt.Fprintln(r.Err, proj.Report.String())
	}

	sess, err := compose.Start(ctx, prep, opts)
	if err != nil {
		return "", err
	}
	defer func() {
		if cerr := sess.Close(context.Background()); cerr != nil && err == nil {
			err = cerr
		}
	}()

	if sess.SandboxNotice != "" {
		fmt.Fprintln(r.Err, sess.SandboxNotice)
	}
	if sess.Resumed {
		fmt.Fprintf(r.Err, "resuming session %s\n", sess.ID)
	}
	if err := r.pump(ctx, sess); err != nil {
		return sess.ID, err
	}
	return sess.ID, nil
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
			// A turn is stopped by a signal far more often than it is stopped
			// by anything else. Without this the process dies mid-run: no
			// interrupt reaches the engine, the deferred Close never runs (so
			// the turn is not captured into memory), and the session log has no
			// terminal event at all.
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			why := &signalReason{}
			go why.watch(ctx)

			r := runner{
				Out: cmd.OutOrStdout(),
				Err: cmd.ErrOrStderr(),
				In:  cmd.InOrStdin(),
				interrupted: func() string {
					if s := why.get(); s != "" {
						return "interrupted (" + s + ")"
					}
					return "interrupted"
				},
			}
			sessionID, err := r.run(ctx, in)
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
	cmd.Flags().StringSliceVar(&in.DelegateAgent, "delegate-agent", nil,
		"external ACP agent command this agent may delegate subtasks to (repeatable)")
	_ = cmd.MarkFlagRequired("agent")
	return cmd
}

// signalReason remembers which signal stopped the run, so the durable record
// says SIGINT rather than a vague "interrupted".
type signalReason struct {
	mu   sync.Mutex
	what string
}

func (w *signalReason) watch(ctx context.Context) {
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigc)
	select {
	case sig := <-sigc:
		w.mu.Lock()
		w.what = sig.String()
		w.mu.Unlock()
	case <-ctx.Done():
	}
}

func (w *signalReason) get() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.what
}
