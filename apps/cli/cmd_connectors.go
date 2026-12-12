package main

// The connector catalog, as a command.
//
// Two jobs: show what lipstick already knows how to sign an agent into (so a
// definition's `type:` has a discoverable namespace), and show what it does not
// know and why. The second half is not padding — a catalog that silently omits
// Sentry looks like an oversight, while a catalog that says "OAuth only, a
// static secret cannot sign this in" tells the truth about the boundary
// (ADR-0038 non-goal, ADR-0040).
//
// Nothing here touches the network or a secret value: `show` prints the
// injection *site*, never the token.

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/agentfile"
	"github.com/lipstick-dev/lipstick/connector"
	"github.com/lipstick-dev/lipstick/connector/login"
	"github.com/lipstick-dev/lipstick/credential"
)

func newConnectorsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "connectors",
		Short: "List and inspect the built-in connector catalog",
		Long: "A connector is one system an agent is signed into: a name (also the tool\n" +
			"prefix), a credential name, and either a `type:` preset from this catalog or\n" +
			"an explicit `mcp:` server. `type:` is shorthand for a launch spec lipstick\n" +
			"maintains; the token is still yours, in the local credential store.",
	}
	cmd.AddCommand(newConnectorsListCmd(), newConnectorsShowCmd(), newConnectorsLoginCmd(), newConnectorsStatusCmd())
	return cmd
}

func newConnectorsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List preset types and the systems that cannot be preset",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "TYPE\tTRANSPORT\tAUTH\tSECRET SITE\tNEEDS\tSUMMARY")
			for _, p := range connector.All() {
				needs := p.Needs
				if needs == "" {
					needs = "-"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
					p.Name, p.Transport, authName(p.Auth), p.SecretSite(), needs, p.Summary)
			}
			if err := w.Flush(); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			hosted, local := 0, 0
			for _, p := range connector.All() {
				if p.Needs == "" {
					hosted++
				} else {
					local++
				}
			}
			fmt.Fprintf(out, "\n%d of %d presets need nothing on this machine (hosted endpoint); %d launch a local server.\n",
				hosted, hosted+local, local)

			missing := connector.Missing()
			if len(missing) == 0 {
				return nil
			}
			fmt.Fprintln(out, "\nnot preset (a static secret cannot sign these in):")
			for _, m := range missing {
				fmt.Fprintf(out, "  %-13s %s\n", m.Name, wrapWords(m.Why, 78, "                "))
			}
			fmt.Fprintln(out, "\nany other MCP server works too: write `mcp:` in the definition instead of `type:`.")
			return nil
		},
	}
}

func newConnectorsShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <type>",
		Short: "Show one preset: launch spec, injection site, setup steps",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			p, ok := connector.Lookup(args[0])
			if !ok {
				for _, m := range connector.Missing() {
					if m.Name == args[0] {
						fmt.Fprintf(out, "%s is not a preset: %s\n", m.Title, m.Why)
						fmt.Fprintf(out, "details: %s\n", m.DocsURL)
						return nil
					}
				}
				return fmt.Errorf("unknown type %q (known: %s)", args[0], strings.Join(connector.Names(), ", "))
			}

			fmt.Fprintf(out, "%s — %s\n", p.Name, p.Title)
			fmt.Fprintf(out, "  %s\n\n", p.Summary)
			fmt.Fprintf(out, "  launch:  %s\n", p.Launch())
			fmt.Fprintf(out, "  auth:    %s\n", authLine(p))
			fmt.Fprintf(out, "  secret:  %s\n", p.SecretSite())
			if p.Needs != "" {
				fmt.Fprintf(out, "  needs:   %s %s\n", p.Needs, pathState(p.Needs))
			} else {
				fmt.Fprint(out, "  needs:   nothing local (hosted endpoint)\n")
			}
			if p.Hosted != "" {
				fmt.Fprintf(out, "  hosted:  %s (OAuth sign-in; not used by this preset)\n", p.Hosted)
			}
			fmt.Fprintf(out, "  docs:    %s\n", p.Setup)
			if p.Note != "" {
				fmt.Fprintf(out, "  note:    %s\n", wrapWords(p.Note, 74, "           "))
			}

			fmt.Fprint(out, "\nto sign an agent in, add this to its agent.yaml:\n\n")
			fmt.Fprint(out, "  connectors:\n")
			fmt.Fprintf(out, "    - name: %s\n", p.Name)
			fmt.Fprintf(out, "      type: %s\n", p.Name)
			fmt.Fprintf(out, "      secret: %s\n", p.Name)
			if p.Auth == connector.AuthOAuth {
				fmt.Fprint(out, "\nthen sign in; the browser opens and the credential refreshes itself afterwards:\n\n")
				fmt.Fprintf(out, "  lipstick connectors login %s\n", p.Name)
			} else {
				fmt.Fprint(out, "\nthen put the token in the credential store (it is never printed back):\n\n")
				fmt.Fprintf(out, "  lipstick secrets set %s\n", p.Name)
			}
			fmt.Fprintf(out, "\nand name the consequences your policy should decide, e.g. approvals.allow: [\"%s__\"]\n", p.Name)
			return nil
		},
	}
}

// pathState reports whether a prerequisite executable exists, without running
// it: `show` is documentation, not a probe of the network or the daemon.
func pathState(bin string) string {
	if _, err := exec.LookPath(bin); err != nil {
		return "(not on PATH — install it first)"
	}
	return "(found)"
}

// wrapWords wraps s to width, indenting continuation lines. The tabwriter
// above handles tabular output; prose needs this instead.
func wrapWords(s string, width int, indent string) string {
	words := strings.Fields(s)
	var b strings.Builder
	line := 0
	for i, w := range words {
		if i > 0 {
			if line+1+len(w) > width {
				b.WriteString("\n" + indent)
				line = 0
			} else {
				b.WriteString(" ")
				line++
			}
		}
		b.WriteString(w)
		line += len(w)
	}
	return b.String()
}

// authName is the one-word form for the table.
func authName(a connector.AuthKind) string {
	if a == connector.AuthOAuth {
		return "oauth"
	}
	return "token"
}

// authLine explains how the token arrives and how it stays fresh.
func authLine(p connector.Preset) string {
	if p.Auth == connector.AuthOAuth {
		line := "oauth sign-in (`lipstick connectors login " + p.Name + "`), refreshes itself"
		if len(p.Scopes) > 0 {
			line += "; scopes " + strings.Join(p.Scopes, " ")
		}
		return line
	}
	return "static token (`lipstick secrets set " + p.Name + "`)"
}

// newConnectorsLoginCmd is the first half of OAuth: the authorization a stored
// refresh token cannot perform for you (ADR-0041).
func newConnectorsLoginCmd() *cobra.Command {
	var (
		secret       string
		stateDir     string
		clientID     string
		clientSecret string
		scopes       []string
		noBrowser    bool
		wait         time.Duration
	)
	cmd := &cobra.Command{
		Use:   "login <type>",
		Short: "Sign in to a hosted connector with OAuth",
		Long: "Runs the authorization-code flow with PKCE against the provider's own MCP\n" +
			"endpoint, registers a loopback client if the server allows it, and stores a\n" +
			"credential that refreshes itself. The token never appears in agent.yaml, on\n" +
			"the command line, or in the digest.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			p, ok := connector.Lookup(args[0])
			if !ok {
				return unknownType(args[0])
			}
			if p.Auth != connector.AuthOAuth {
				return fmt.Errorf("%s uses a static token, not OAuth: `lipstick secrets set %s` (see `lipstick connectors show %s`)",
					p.Name, p.Name, p.Name)
			}
			if secret == "" {
				secret = p.Name
			}
			store, err := openCredentialStore(stateDir)
			if err != nil {
				return err
			}
			opts := login.Options{
				Store: store,
				Out:   out,
				Wait:  wait,
			}
			if noBrowser {
				// No browser on this machine: the URL is printed and the
				// redirect is pasted back. This is the SSH/daemon path.
				opts.Paste = cmd.InOrStdin()
			} else {
				opts.Open = login.OpenBrowser
			}
			res, err := login.Run(cmd.Context(), login.Request{
				Type:         p.Name,
				Endpoint:     p.Endpoint,
				Secret:       secret,
				Scopes:       scopes,
				ClientID:     clientID,
				ClientSecret: clientSecret,
			}, opts)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "\n%s: signed in\n", res.Type)
			fmt.Fprintf(out, "  issuer:  %s\n", res.Issuer)
			fmt.Fprintf(out, "  client:  %s\n", res.ClientID)
			if len(res.Scopes) > 0 {
				fmt.Fprintf(out, "  scopes:  %s\n", strings.Join(res.Scopes, " "))
			}
			fmt.Fprintf(out, "  secret:  %s\n", res.Secret)
			fmt.Fprintf(out, "  expires: %s\n", res.ExpiresAt.Format(time.RFC3339))
			if res.Refreshable {
				fmt.Fprintf(out, "  refresh: yes (the next session renews it automatically)\n")
			} else {
				fmt.Fprintf(out, "  refresh: no (sign in again when it expires)\n")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&secret, "secret", "", "credential name to store (default: the type)")
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory (default $LIPSTICK_STATE or ~/.lipstick)")
	cmd.Flags().StringVar(&clientID, "client-id", "", "skip dynamic registration and use this client id")
	cmd.Flags().StringVar(&clientSecret, "client-secret", "", "client secret for a pre-registered client")
	cmd.Flags().StringSliceVar(&scopes, "scope", nil, "scopes to request (default: the server's own default)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the URL and read the redirect from stdin (SSH, containers)")
	cmd.Flags().DurationVar(&wait, "timeout", 5*time.Minute, "how long to wait for the sign-in to finish")
	return cmd
}

// unknownType turns a typo into the two useful answers: the known types, and
// the systems that are known but not signable.
func unknownType(name string) error {
	for _, m := range connector.Missing() {
		if m.Name == name {
			return fmt.Errorf("%s is not a preset: %s", m.Title, m.Why)
		}
	}
	return fmt.Errorf("unknown type %q (known: %s)", name, strings.Join(connector.Names(), ", "))
}

// newConnectorsStatusCmd answers the question a declaration cannot: for the
// agent in front of me, what is actually signed in right now?
//
// It is a report, not a gate: `doctor` fails and refuses a session, this prints
// the table and says what needs a command run. A status that exits non-zero
// gets wrapped in `|| true` and stops being read.
func newConnectorsStatusCmd() *cobra.Command {
	var (
		agentDir string
		stateDir string
		asJSON   bool
	)
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show which of this agent's connectors are signed in",
		Long: "Compares the agent's `connectors:` with the credential store. It reports what\n" +
			"is stored (static token, refreshable, expired, nothing) and the command that\n" +
			"fixes each unsigned one. It does not call the network: whether a refresh works\n" +
			"is a question only the provider can answer.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			def, err := agentfile.Load(agentDir)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			now := time.Now()

			statuses := make([]connector.Status, 0, len(def.Connectors))
			for _, c := range def.Connectors {
				statuses = append(statuses, connector.Describe(c, storedValue(stateDir, c.Secret), now))
			}

			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(statuses)
			}
			if len(statuses) == 0 {
				fmt.Fprintf(out, "%s declares no connectors.\n", def.Name)
				return nil
			}

			w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "CONNECTOR\tTYPE\tAUTH\tSECRET\tSTATE")
			unsigned := 0
			for _, st := range statuses {
				if !st.SignedIn() {
					unsigned++
				}
				typ := st.Type
				if typ == "" {
					typ = "-"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
					st.Name, typ, authName(st.Auth), st.Secret, stateText(st, now))
			}
			if err := w.Flush(); err != nil {
				return err
			}
			if unsigned > 0 {
				fmt.Fprintf(out, "\n%d of %d not signed in; a session that declares them refuses to start.\n",
					unsigned, len(statuses))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&agentDir, "agent", ".", "agent directory")
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory (default $LIPSTICK_STATE or ~/.lipstick)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "machine-readable output")
	return cmd
}

// storedValue reads one credential and reports only what a status needs. The
// value never leaves this function; `connector` stays free of the store port.
func storedValue(stateDir, name string) connector.Stored {
	raw, err := readSecret(stateDir, name)
	if err != nil || raw == "" {
		return connector.Stored{}
	}
	stored := connector.Stored{Present: true}
	if v, ok := credential.ParseOAuth(raw); ok {
		stored.Refreshable = true
		stored.ExpiresAt = v.ExpiresAt
	}
	return stored
}

// stateText is the human half of connector.State: what it means, and what to do
// about it.
func stateText(st connector.Status, now time.Time) string {
	switch st.State {
	case connector.StateUnsigned:
		if st.Remedy != "" {
			return "not signed in — " + st.Remedy
		}
		return "not signed in"
	case connector.StateStatic:
		if st.Auth == connector.AuthOAuth {
			return "static token (will not renew; `lipstick connectors login " + st.Name + "` fixes that)"
		}
		return "static token"
	case connector.StateExpired:
		return "expired — renews on the next tool call"
	case connector.StateRefreshable:
		if st.ExpiresAt.IsZero() {
			return "refreshable"
		}
		if d := st.ExpiresAt.Sub(now); d < 48*time.Hour {
			return "refreshable, expires in " + humanUntil(st.ExpiresAt, now)
		}
		// A month out is a date, not a duration: "1115d" is arithmetic, not
		// information.
		return "refreshable, expires " + st.ExpiresAt.Format(time.DateOnly)
	default:
		return string(st.State)
	}
}

// humanUntil renders a near-term distance the way a person says it. Anything
// past two days is a date instead (see stateText): seconds and days-since-epoch
// are noise on a credential nobody rotates that often.
func humanUntil(at, now time.Time) string {
	d := at.Sub(now)
	if d < 0 {
		d = -d
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}
