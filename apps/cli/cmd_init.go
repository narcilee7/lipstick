package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

func newInitCmd() *cobra.Command {
	var kind string
	cmd := &cobra.Command{
		Use:   "init [dir]",
		Short: "Write a personal or domain agent definition",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			if _, err := os.Stat(filepath.Join(dir, "agent.yaml")); err == nil {
				return fmt.Errorf("init: %s already has an agent.yaml", dir)
			}
			files, err := initFiles(kind)
			if err != nil {
				return err
			}
			for rel, body := range files {
				path := filepath.Join(dir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
					return err
				}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "wrote %s (%s)\n", dir, kind)
			return nil
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "personal", "personal or domain")
	return cmd
}

func initFiles(kind string) (map[string]string, error) {
	switch kind {
	case "personal":
		return map[string]string{
			// The commented connector is the whole point of the catalog: three
			// lines and a secret instead of six lines of server plumbing.
			// `lipstick connectors list` names the rest.
			"agent.yaml": "name: personal\nharness: pi\napprovals: ask\n" +
				"# connectors:\n" +
				"#   - name: github\n" +
				"#     type: github\n" +
				"#     secret: github\n",
			"context/persona.md":    "# Persona\n\nYou are the owner's agent. Act in the world they gave you, and ask before a consequence they did not already allow.\n",
			"skills/notes/SKILL.md": "# Notes\n\nKeep a short record of what the owner asked you to remember.\n",
		}, nil
	case "domain":
		return map[string]string{
			"agent.yaml": `name: domain
harness: pi
approvals: ask
connectors:
  - name: records
    secret: records
    mcp:
      command: ["records-mcp"]
      env:
        RECORDS_TOKEN: ${secret:records}
`,
			"context/persona.md":      "# Persona\n\nYou work in one domain. The records system is the system of record. Do not invent a second one.\n",
			"skills/records/SKILL.md": "# Records\n\nRead and update the domain system through the records connector.\n",
		}, nil
	default:
		return nil, fmt.Errorf("init: kind must be personal or domain (got %q)", kind)
	}
}
