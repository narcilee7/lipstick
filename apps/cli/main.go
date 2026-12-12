// Command lipstick is the product binary: the CLI face of the same Host and
// Gateway services the daemon runs.
//
// Subcommand wiring, flag parsing, help and completion come from
// github.com/spf13/cobra (ADR-0002 fixes it as the CLI choice). This file only
// declares the command tree and what each command asks the framework to do.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/capability"
	ingress "github.com/lipstick-dev/lipstick/gateway/mcp"
)

// version is injected at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := newRootCmd().Execute(); err != nil {
		// SilenceErrors is on so cobra does not print usage for runtime
		// failures; the actual error still has to reach the user.
		fmt.Fprintln(os.Stderr, "lipstick:", err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "lipstick",
		Short:         "Compose intelligence. Run it anywhere.",
		Long:          "lipstick is the composable agent framework: any harness, any environment, any interface.",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newVersionCmd(), newMCPCmd(), newRunCmd(), newSessionsCmd())
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the lipstick version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintln(cmd.OutOrStdout(), version)
			return nil
		},
	}
}

// newMCPCmd exposes the Capability Bridge ingress. A harness is pointed at one
// of these transports and then asks lipstick for tools instead of bringing its
// own.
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

			// The catalog is populated by the host once definitions load;
			// an empty catalog is a valid, honest starting point.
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
