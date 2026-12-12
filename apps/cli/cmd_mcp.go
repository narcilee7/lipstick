package main

// The MCP command has two roles, both transports rather than product logic:
// serve the registry (stdio/socket), or bridge a harness's stdio to a live
// ingress socket. The live registry belongs to a run (see internal/pipeline).

import (
	"fmt"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/capability"
	ingress "github.com/lipstick-dev/lipstick/gateway/mcp"
)

func newMCPCmd() *cobra.Command {
	var (
		stdio    bool
		socket   string
		upstream string
	)
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve the capability registry over MCP",
		Long: "Serves lipstick's tool catalog to a harness over the Model Context Protocol.\n" +
			"Use --stdio when the harness spawns lipstick itself, or --socket to let several\n" +
			"harness processes share one ingress.\n\n" +
			"With --upstream, the command is a stdio bridge: it passes MCP framing to a\n" +
			"running ingress socket, which is how a harness that only speaks stdio reaches\n" +
			"the live registry of `lipstick run`.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if upstream != "" {
				if !stdio || socket != "" {
					return fmt.Errorf("--upstream requires --stdio and cannot be combined with --socket")
				}
			} else if stdio == (socket != "") {
				return fmt.Errorf("exactly one of --stdio or --socket is required")
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			if upstream != "" {
				return ingress.Bridge(ctx, upstream, cmd.InOrStdin(), cmd.OutOrStdout())
			}

			// The catalog is populated by the host once definitions load; an
			// empty catalog is a valid, honest starting point.
			srv, err := ingress.New(capability.NewRegistry(), ingress.Identity{
				Name:    "lipstick",
				Version: version,
			})
			if err != nil {
				return err
			}
			if stdio {
				return srv.RunStdio(ctx)
			}
			return srv.Serve(ctx, socket)
		},
	}
	cmd.Flags().BoolVar(&stdio, "stdio", false, "serve MCP over stdin/stdout")
	cmd.Flags().StringVar(&socket, "socket", "", "serve MCP on a Unix socket path")
	cmd.Flags().StringVar(&upstream, "upstream", "", "bridge stdio to an ingress socket path")
	return cmd
}
