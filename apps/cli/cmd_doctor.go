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
	"github.com/lipstick-dev/lipstick/connector"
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
		if _, lookupErr := exec.LookPath(def.Harness); lookupErr != nil {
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
		for _, line := range connectorStatus(def, dir) {
			if line.failed {
				failed = true
			}
			fmt.Fprintf(&b, "%s\n", line.text)
		}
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

// readSecret reads one value from the local store, for reporting only. The
// value never leaves this function.
func readSecret(stateDir, name string) (string, error) {
	store, err := credential.Open(stateDir)
	if err != nil {
		return "", err
	}
	return store.Get(context.Background(), name)
}

// connectorCheck is one readiness line for one declared connector.
type connectorCheck struct {
	text   string
	failed bool
}

// connectorStatus asks the same questions compose will ask at startup: does the
// preset exist, is the thing that launches it installed, and — for an OAuth
// connector — is the stored credential one that renews itself?
//
// The point of doctor is that a connector which cannot start is discovered
// here, at the kitchen table, rather than when the agent first tries to use its
// tools and the model reports a mystery.
func connectorStatus(def agent.Definition, stateDir string) []connectorCheck {
	out := make([]connectorCheck, 0, len(def.Connectors))
	for _, c := range def.Connectors {
		if c.Type == "" {
			out = append(out, connectorCheck{text: fmt.Sprintf("connector: ok (%s, explicit mcp)", c.Name)})
			continue
		}
		p, ok := connector.Lookup(c.Type)
		if !ok {
			out = append(out, connectorCheck{
				text:   fmt.Sprintf("connector: fail (%s: unknown type %q; see `lipstick connectors list`)", c.Name, c.Type),
				failed: true,
			})
			continue
		}
		if p.Needs != "" {
			if _, err := exec.LookPath(p.Needs); err != nil {
				out = append(out, connectorCheck{
					text:   fmt.Sprintf("connector: fail (%s via %s needs %q on PATH)", c.Name, p.Name, p.Needs),
					failed: true,
				})
				continue
			}
		}
		auth := "static token"
		if p.Auth == connector.AuthOAuth {
			switch raw, err := readSecret(stateDir, c.Secret); {
			case err != nil:
				// The `secrets:` line below fails for this; here it is the
				// reason, and the command that fixes it.
				auth = "oauth, not signed in yet (`lipstick connectors login " + c.Name + "`)"
			case credential.IsOAuth(raw):
				auth = "oauth, refreshes itself"
			default:
				// Signing in without a refresh token is allowed; it is just
				// not something to discover three weeks later.
				auth = "oauth, but the stored credential does not refresh — sign in again when it expires"
			}
		}
		out = append(out, connectorCheck{
			text: fmt.Sprintf("connector: ok (%s via %s, %s, %s)", c.Name, p.Name, p.SecretSite(), auth),
		})
	}
	return out
}

func missingSecrets(def agent.Definition, stateDir string) []string {
	raw, err := json.Marshal(def)
	if err != nil {
		return []string{"unreadable definition"}
	}
	seen := map[string]struct{}{}
	var names []string
	add := func(name string) {
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	for _, m := range secretRef.FindAllStringSubmatch(string(raw), -1) {
		add(strings.TrimSpace(m[1]))
	}
	// A preset connector carries its ${secret:…} reference in the catalog, not
	// in the definition, so the JSON scan above cannot see it. Ask the
	// declaration directly: this is the same name compose will Get.
	for _, c := range def.Connectors {
		add(c.Secret)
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
