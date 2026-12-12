package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/state"
)

func newStateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "state",
		Short: "Export or import the state directory",
	}
	cmd.AddCommand(newStateExportCmd(), newStateImportCmd())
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
