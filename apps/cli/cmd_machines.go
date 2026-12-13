package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/agentfile"
	"github.com/lipstick-dev/lipstick/state"
)

type machineRecord struct {
	Name string `json:"name"`
	Host string `json:"host"`
}

func newMachinesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "machines",
		Short: "List the machines an agent can be placed on",
	}
	var agentDir, stateDir string
	cmd.Flags().StringVar(&agentDir, "agent", ".", "agent directory")
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		lines, err := listMachines(agentDir, stateDir)
		if err != nil {
			return err
		}
		if len(lines) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "(no machines)")
			return nil
		}
		fmt.Fprintln(cmd.OutOrStdout(), strings.Join(lines, "\n"))
		return nil
	}
	cmd.AddCommand(newMachinesAddCmd())
	return cmd
}

func newMachinesAddCmd() *cobra.Command {
	var stateDir string
	cmd := &cobra.Command{
		Use:   "add <name> <user@host>",
		Short: "Remember a machine in the state directory",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := state.Dir(stateDir)
			if err != nil {
				return err
			}
			recs, err := readMachines(dir)
			if err != nil {
				return err
			}
			recs = append(recs, machineRecord{Name: args[0], Host: args[1]})
			if err := writeMachines(dir, recs); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "added %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory")
	return cmd
}

func listMachines(agentDir, stateDir string) ([]string, error) {
	var lines []string
	if def, err := agentfile.Load(agentDir); err == nil {
		for _, env := range def.Environments {
			if env.Kind == "ssh" && env.SSH != nil {
				lines = append(lines, fmt.Sprintf("%s\t%s@%s\tdefinition", env.Name, env.SSH.User, env.SSH.Addr))
			}
		}
	}
	dir, err := state.Dir(stateDir)
	if err != nil {
		return nil, err
	}
	recs, err := readMachines(dir)
	if err != nil {
		return nil, err
	}
	for _, rec := range recs {
		lines = append(lines, fmt.Sprintf("%s\t%s\tsaved", rec.Name, rec.Host))
	}
	return lines, nil
}

func machinesPath(dir string) string { return filepath.Join(dir, "machines.json") }

func readMachines(dir string) ([]machineRecord, error) {
	data, err := os.ReadFile(machinesPath(dir))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var recs []machineRecord
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(data, &recs); err != nil {
		return nil, err
	}
	return recs, nil
}

func writeMachines(dir string, recs []machineRecord) error {
	data, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(machinesPath(dir), append(data, '\n'), 0o600)
}
