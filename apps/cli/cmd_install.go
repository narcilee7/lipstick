package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

func newInstallCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install a domain agent or a skill from a local directory",
	}
	cmd.AddCommand(newInstallAgentCmd(), newInstallSkillCmd())
	return cmd
}

func newInstallAgentCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "agent <src> <dest>",
		Short: "Copy an agent directory",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := os.Stat(filepath.Join(args[0], "agent.yaml")); err != nil {
				return fmt.Errorf("install: %s has no agent.yaml", args[0])
			}
			if _, err := os.Stat(filepath.Join(args[1], "agent.yaml")); err == nil {
				return fmt.Errorf("install: %s already has an agent.yaml", args[1])
			}
			if err := copyTree(args[0], args[1]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "installed agent %s\n", args[1])
			return nil
		},
	}
}

func newInstallSkillCmd() *cobra.Command {
	var agentDir string
	cmd := &cobra.Command{
		Use:   "skill <src>",
		Short: "Copy a skill directory into an agent",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := os.Stat(filepath.Join(args[0], "SKILL.md")); err != nil {
				return fmt.Errorf("install: %s has no SKILL.md", args[0])
			}
			name := filepath.Base(args[0])
			dest := filepath.Join(agentDir, "skills", name)
			if err := copyTree(args[0], dest); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "installed skill %s\n", name)
			return nil
		},
	}
	cmd.Flags().StringVar(&agentDir, "agent", ".", "agent directory")
	return cmd
}

func copyTree(src, dst string) error {
	src, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if strings.HasPrefix(rel, "..") {
			return fmt.Errorf("install: %s escapes %s", p, src)
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("install: refusing symlink %s", rel)
		}
		if mkdirErr := os.MkdirAll(filepath.Dir(target), 0o755); mkdirErr != nil {
			return mkdirErr
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}
