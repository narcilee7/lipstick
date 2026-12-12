package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/agentfile"
	"github.com/lipstick-dev/lipstick/credential"
	"github.com/lipstick-dev/lipstick/state"
)

func newDoctorCmd() *cobra.Command {
	var agentDir, stateDir string
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check that an agent can be hosted on this machine",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			report, err := doctorReport(agentDir, stateDir)
			fmt.Fprint(cmd.OutOrStdout(), report)
			if err != nil {
				return err
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&agentDir, "agent", ".", "agent directory")
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory (default $LIPSTICK_STATE or ~/.lipstick)")
	return cmd
}

func doctorReport(agentDir, stateDir string) (string, error) {
	var b strings.Builder
	var failed bool
	def, err := agentfile.Load(agentDir)
	if err != nil {
		fmt.Fprintf(&b, "definition: fail (%v)\n", err)
		return b.String(), err
	}
	fmt.Fprintf(&b, "definition: ok (%s, %s)\n", def.Name, def.Digest()[:12])

	switch def.Harness {
	case "", "fake":
		fmt.Fprintf(&b, "harness: ok (%s)\n", def.Harness)
	default:
		if _, err := exec.LookPath(def.Harness); err != nil {
			fmt.Fprintf(&b, "harness: fail (%s is not on PATH)\n", def.Harness)
			failed = true
		} else {
			fmt.Fprintf(&b, "harness: ok (%s)\n", def.Harness)
		}
	}

	dir, err := state.Dir(stateDir)
	if err != nil {
		fmt.Fprintf(&b, "state: fail (%v)\n", err)
		failed = true
	} else {
		fmt.Fprintf(&b, "state: ok (%s)\n", dir)
		missing := missingSecrets(def, dir)
		if len(missing) == 0 {
			fmt.Fprintf(&b, "secrets: ok\n")
		} else {
			fmt.Fprintf(&b, "secrets: fail (missing %s)\n", strings.Join(missing, ", "))
			failed = true
		}
	}
	if failed {
		return b.String(), fmt.Errorf("doctor: not ready")
	}
	return b.String(), nil
}

var secretRef = regexp.MustCompile(`\$\{secret:([^}]+)\}`)

func missingSecrets(def agent.Definition, stateDir string) []string {
	raw, err := json.Marshal(def)
	if err != nil {
		return []string{"unreadable definition"}
	}
	seen := map[string]struct{}{}
	var names []string
	for _, m := range secretRef.FindAllStringSubmatch(string(raw), -1) {
		name := strings.TrimSpace(m[1])
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil
	}
	store, err := credential.Open(stateDir)
	if err != nil {
		return names
	}
	var missing []string
	for _, name := range names {
		if _, err := store.Get(context.Background(), name); err != nil {
			missing = append(missing, name)
		}
	}
	return missing
}
