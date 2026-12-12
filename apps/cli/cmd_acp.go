package main

// The ACP command is a transport shim, not product logic: it exposes a lipstick
// agent to an ACP client (an editor or another orchestrator) over stdio.
//
// Mapping decisions live in gateway/acp and ADR-0011. Composition lives in
// internal/pipeline; this file only wires flags to those two and keeps stdout
// clean, because stdout is the protocol channel.

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/apps/cli/internal/pipeline"
	"github.com/lipstick-dev/lipstick/gateway/acp"
)

func newACPCmd(version string) *cobra.Command {
	var in runInput

	cmd := &cobra.Command{
		Use:   "acp",
		Short: "Serve an agent over the Agent Client Protocol (stdio)",
		Long: "Exposes lipstick to an ACP client: session/new maps the client's world onto a\n" +
			"session, session/prompt runs a turn, session/update streams our events, and\n" +
			"ACP permission requests are answered by lipstick's approval broker.\n\n" +
			"Nothing is written to stdout except protocol frames; diagnostics go to stderr.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			sessions, err := pipeline.NewACPSessions(ctx, in.options(), version)
			if err != nil {
				return err
			}
			defer func() { _ = sessions.Close(context.Background()) }()

			srv, err := acp.New(sessions, acp.Implementation{
				Name:    "lipstick",
				Version: version,
			})
			if err != nil {
				return err
			}

			// stdout belongs to the protocol. Signals and diagnostics use
			// stderr so a client never sees a stray line as a frame.
			fmt.Fprintln(cmd.ErrOrStderr(), "lipstick acp: serving on stdio")
			return srv.Serve(ctx, cmd.InOrStdin(), os.Stdout)
		},
	}

	cmd.Flags().StringVar(&in.AgentDir, "agent", "", "agent definition directory (required)")
	cmd.Flags().StringVar(&in.Harness, "harness", "", "override the definition's harness")
	cmd.Flags().StringVar(&in.Binary, "binary", "", "harness binary path")
	cmd.Flags().StringVar(&in.StateDir, "state", "", "state directory (default $LIPSTICK_STATE or ~/.lipstick)")
	cmd.Flags().StringVar(&in.Workspace, "workspace", "", "default workspace (an ACP session/new cwd overrides it)")
	cmd.Flags().BoolVar(&in.NoPersist, "no-persist", false, "do not write sessions or events to disk")
	_ = cmd.MarkFlagRequired("agent")
	return cmd
}
