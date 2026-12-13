package main

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/state"
)

func newStateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "state",
		Short: "Export, import or prune the state directory",
	}
	cmd.AddCommand(newStateExportCmd(), newStateImportCmd(), newStatePruneCmd(), newStateVacuumCmd())
	return cmd
}

func newStateExportCmd() *cobra.Command {
	var stateDir, file string
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Write the state directory to a gzipped tar (it contains secrets)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := state.Dir(stateDir)
			if err != nil {
				return err
			}
			f, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			err = state.Export(dir, f)
			cerr := f.Close()
			if err != nil {
				return err
			}
			if cerr != nil {
				return cerr
			}
			fmt.Fprintf(cmd.OutOrStdout(), "exported %s\n", file)
			return nil
		},
	}
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory")
	cmd.Flags().StringVar(&file, "file", "lipstick-state.tar.gz", "archive path")
	return cmd
}

func newStateImportCmd() *cobra.Command {
	var stateDir, file string
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Read a state archive into the state directory",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := state.Dir(stateDir)
			if err != nil {
				return err
			}
			f, err := os.Open(file)
			if err != nil {
				return err
			}
			defer f.Close()
			if err := state.Import(dir, f); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "imported %s\n", file)
			return nil
		},
	}
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory")
	cmd.Flags().StringVar(&file, "file", "lipstick-state.tar.gz", "archive path")
	return cmd
}

// newStatePruneCmd is the retention the daemon does not do for itself: one
// event per tool call, forever, is a file that only grows.
func newStatePruneCmd() *cobra.Command {
	var (
		stateDir  string
		keep      int
		olderThan time.Duration
		vacuum    bool
		dryRun    bool
	)
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Delete sessions outside a retention window",
		Long: "Removes session records and their durable events. `--keep` keeps the newest N\n" +
			"sessions; `--older-than` removes sessions last touched longer ago than that.\n" +
			"A session that fails either bound is removed. Deleted sessions cannot be\n" +
			"replayed or resumed — export first if the history matters.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ret := state.Retention{KeepSessions: keep, OlderThan: olderThan}
			if err := ret.Validate(); err != nil {
				return err
			}
			db, err := state.Open(stateDir)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			if dryRun {
				sessions, listErr := db.Store().Sessions().List(cmd.Context())
				if listErr != nil {
					return listErr
				}
				would := ret.Preview(sessions, time.Now())
				fmt.Fprintf(cmd.OutOrStdout(), "would remove %d of %d sessions\n", would, len(sessions))
				return nil
			}

			res, err := state.Prune(cmd.Context(), db, ret, time.Now())
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "pruned %d sessions, %d events\n", res.Sessions, res.Events)
			if vacuum {
				if err := db.Vacuum(cmd.Context()); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "vacuumed")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory (default $LIPSTICK_STATE or ~/.lipstick)")
	cmd.Flags().IntVar(&keep, "keep", 0, "keep the newest N sessions (0 = no count bound)")
	cmd.Flags().DurationVar(&olderThan, "older-than", 0, "remove sessions untouched for longer than this (e.g. 720h)")
	cmd.Flags().BoolVar(&vacuum, "vacuum", false, "compact the database afterwards (WAL checkpoint + VACUUM)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would be removed")
	return cmd
}

func newStateVacuumCmd() *cobra.Command {
	var stateDir string
	cmd := &cobra.Command{
		Use:   "vacuum",
		Short: "Compact the database (checkpoint the WAL, then VACUUM)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			db, err := state.Open(stateDir)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()
			if err := db.Vacuum(cmd.Context()); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "vacuumed")
			return nil
		},
	}
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory (default $LIPSTICK_STATE or ~/.lipstick)")
	return cmd
}
