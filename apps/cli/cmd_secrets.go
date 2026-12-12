package main

// Local credential store commands. Values are written once and never printed:
// listing shows names so an operator can see what exists without turning the
// terminal into a secret exfiltration tool.

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/credential"
	"github.com/lipstick-dev/lipstick/state"
)

func newSecretsCmd() *cobra.Command {
	var stateDir string
	cmd := &cobra.Command{
		Use:   "secrets",
		Short: "Manage the local credential store",
		Long: "Definitions reference secrets as ${secret:name}; values live in the state\n" +
			"directory's credential store (0600), not in agent.yaml and not in the digest.",
	}
	cmd.PersistentFlags().StringVar(&stateDir, "state", "", "state directory (default $LIPSTICK_STATE or ~/.lipstick)")

	set := &cobra.Command{
		Use:   "set <name>",
		Short: "Store a secret (value from --value or stdin)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			value, _ := cmd.Flags().GetString("value")
			if !cmd.Flags().Changed("value") {
				data, err := io.ReadAll(cmd.InOrStdin())
				if err != nil {
					return err
				}
				value = strings.TrimRight(string(data), "\r\n")
			}
			if value == "" {
				return fmt.Errorf("secret %q would be empty", args[0])
			}
			store, err := openCredentialStore(stateDir)
			if err != nil {
				return err
			}
			if err := store.Set(cmd.Context(), args[0], value); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "stored %s\n", args[0])
			return nil
		},
	}
	set.Flags().String("value", "", "secret value (prefer stdin: it stays out of shell history)")

	list := &cobra.Command{
		Use:   "list",
		Short: "List secret names (never values)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, err := openCredentialStore(stateDir)
			if err != nil {
				return err
			}
			names, err := store.Names(cmd.Context())
			if err != nil {
				return err
			}
			for _, name := range names {
				fmt.Fprintln(cmd.OutOrStdout(), name)
			}
			return nil
		},
	}

	rm := &cobra.Command{
		Use:   "rm <name>",
		Short: "Delete a secret",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := openCredentialStore(stateDir)
			if err != nil {
				return err
			}
			return store.Delete(cmd.Context(), args[0])
		},
	}

	cmd.AddCommand(set, list, rm)
	return cmd
}

func openCredentialStore(stateDir string) (*credential.FileStore, error) {
	dir, err := state.Dir(stateDir)
	if err != nil {
		return nil, err
	}
	return credential.OpenFile(state.CredentialsPath(dir))
}
