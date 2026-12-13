// Command lipstick is the product binary: the CLI face of the same services the
// daemon will run.
//
// This file declares only the command tree. Commands live in cmd_*.go, the run
// pipeline in internal/pipeline, terminal rendering in render.go, and the state
// layout in internal/state. Adding a command must not require touching a run.
package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// Build metadata is injected with -ldflags "-X main.version=... -X main.commit=... -X main.date=...".
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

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
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newVersionCmd(), newMCPCmd(), newRunCmd(), newTUICmd(), newServeCmd(), newSessionsCmd(), newSecretsCmd(), newACPCmd(version), newInitCmd(), newDoctorCmd(), newStateCmd(), newInstallCmd(), newMachinesCmd(), newConnectorsCmd())
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version and build metadata",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintf(cmd.OutOrStdout(), "lipstick %s\ncommit: %s\nbuilt: %s\n", version, commit, date)
			return nil
		},
	}
}
