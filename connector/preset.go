// Package connector is the catalog of systems lipstick already knows how to
// sign an agent into.
//
// A definition signs an agent in with two lines — the identity and a preset:
//
//	connectors:
//	  - name: github
//	    type: github
//	    secret: github
//
// The alternative is spelling out the MCP server by hand (command, env, the
// exact ${secret:…} injection site). That form stays supported and stays
// visible; this package only removes the part that was pure transcription:
// which server to launch, on which transport, and which variable or header
// carries the token (ADR-0038, ADR-0040).
//
// Three rules keep this package honest, and each one has a test:
//
//   - A preset never re-implements a system. It names an MCP server somebody
//     else maintains, at a pinned version.
//   - A preset never sees a secret *value*. Expansion emits a
//     ${secret:<name>} reference, so the injection point is visible in the
//     resolved environment and the value never enters the definition digest.
//   - A preset whose server needs a credential lipstick cannot supply (an
//     interactive OAuth flow, a credentials file, a connection string in argv)
//     is listed as not ready with the reason, rather than shipped and failing
//     later. "Cannot" is a fact worth printing.
//
// This package is a contract package: standard library only, no network, no
// process spawning. It describes; compose launches.
package connector

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lipstick-dev/lipstick/agent"
)

// Transport names. They mirror the MCP transports lipstick can dial.
const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
)

// AuthKind is how a connector gets its token.
type AuthKind string

const (
	// AuthToken is a long-lived token the owner pastes into the credential
	// store once (`lipstick secrets set <name>`).
	AuthToken AuthKind = "token"
	// AuthOAuth is an authorization-code sign-in (`lipstick connectors login`).
	// The stored value refreshes itself (credential.WithOAuth), which is what
	// makes a short-lived token livable.
	AuthOAuth AuthKind = "oauth"
)

// Preset is one system lipstick knows how to launch.
//
// Exactly one of Command (stdio) or Endpoint (http) is set, and exactly one of
// SecretEnv or SecretHeader says where the token goes.
type Preset struct {
	// Name is the `type:` value in a definition.
	Name string
	// Title is the human name of the system.
	Title string
	// Summary is one line of "what the agent can do once signed in".
	Summary string
	// Transport is TransportStdio or TransportHTTP.
	Transport string
	// Command is the argv of a stdio server, already pinned.
	Command []string
	// Endpoint is the URL of a streamable-HTTP server.
	Endpoint string
	// SecretEnv is the environment variable that carries the token (stdio).
	SecretEnv string
	// SecretHeader is the request header that carries the token (http).
	SecretHeader string
	// SecretPrefix is prepended to the token in the header value, e.g.
	// "Bearer ". Empty means the value is the token itself.
	SecretPrefix string
	// Needs is the executable that must exist on PATH for a stdio preset. It
	// is what `lipstick doctor` checks, so a missing prerequisite is a
	// readiness failure and not a mystery at first tool call.
	Needs string
	// Auth is how the token is obtained: AuthToken (pasted into the credential
	// store with `secrets set`) or AuthOAuth (`connectors login`, refreshed
	// afterwards). Both end up as the same header value; only the way it is
	// acquired and kept fresh differs.
	Auth AuthKind
	// Scopes are requested during an OAuth sign-in. Empty means "whatever the
	// server defaults to", which is the least-privilege answer.
	Scopes []string
	// Hosted is the provider's own endpoint, when one exists but cannot be
	// used here because it authenticates interactively. It exists so a local
	// launch has a visible reason: "Notion runs a local server because the
	// hosted one signs in with OAuth". Empty means no hosted server.
	Hosted string
	// Setup is where the owner gets the token.
	Setup string
	// Note is the caveat worth knowing before wiring this one up.
	Note string
}

// NotReady is a system that is known but cannot be signed in today, and why.
// It exists so "why is X missing?" has an answer in the product rather than in
// a commit message.
type NotReady struct {
	Name    string
	Title   string
	Why     string
	DocsURL string
}

// presets is the catalog. Every entry was checked against the server's own
// documentation: argv, transport, and the variable or header that carries the
// token. Versions are pinned, because a flipped default in a moving npm package
// is a session that stops working on a Tuesday.
// The preference is part of the contract and is tested: the provider's hosted
// endpoint first, a local package-runner server (npx) only when no hosted
// endpoint accepts a static token. A container runtime is never the default —
// an image pull and a daemon between the agent and its tool is a tax every
// session pays, and the local form is always available by hand (`mcp:`).
var presets = []Preset{
	{
		Name:      "github",
		Title:     "GitHub",
		Summary:   "repositories, issues, pull requests, code search, actions",
		Transport: TransportHTTP,
		Endpoint:  "https://api.githubcopilot.com/mcp/",
		// The hosted server reads the token from the Authorization header; a
		// personal access token works here, no OAuth flow required.
		SecretHeader: "Authorization",
		SecretPrefix: "Bearer ",
		Setup:        "https://github.com/settings/personal-access-tokens/new",
		Note:         "hosted by GitHub, so nothing runs on this machine. The container is only worth it if you need everything local: write mcp: by hand with `docker run -i --rm -e GITHUB_PERSONAL_ACCESS_TOKEN ghcr.io/github/github-mcp-server`.",
	},
	{
		Name:         "notion",
		Title:        "Notion",
		Summary:      "pages, databases, search across the workspace",
		Transport:    TransportHTTP,
		Endpoint:     "https://mcp.notion.com/mcp",
		SecretHeader: "Authorization",
		SecretPrefix: "Bearer ",
		Auth:         AuthOAuth,
		Setup:        "https://developers.notion.com/docs/mcp",
		Note:         "the hosted server signs in as the owner; share the pages it may see. If you would rather run it locally with an integration token, write mcp: by hand with `npx -y @notionhq/notion-mcp-server@2.6.2` and env NOTION_TOKEN.",
	},
	{
		Name:         "linear",
		Title:        "Linear",
		Summary:      "issues, projects, cycles, team status",
		Transport:    TransportHTTP,
		Endpoint:     "https://mcp.linear.app/mcp",
		SecretHeader: "Authorization",
		SecretPrefix: "Bearer ",
		Setup:        "https://linear.app/settings/api",
		Note:         "a personal API key works as the bearer token; the read-only endpoint is https://mcp.linear.app/mcp/readonly.",
	},
	{
		Name:         "stripe",
		Title:        "Stripe",
		Summary:      "customers, payments, invoices, products",
		Transport:    TransportHTTP,
		Endpoint:     "https://mcp.stripe.com",
		SecretHeader: "Authorization",
		SecretPrefix: "Bearer ",
		Setup:        "https://dashboard.stripe.com/apikeys",
		Note:         "a restricted key is enough for read work and is the safer default; anything the key allows, the agent can do.",
	},
	{
		Name:      "slack",
		Title:     "Slack",
		Summary:   "search messages, read channels, post as the user",
		Transport: TransportStdio,
		Command:   []string{"npx", "-y", "slack-mcp-server@1.3.0", "--transport", "stdio"},
		SecretEnv: "SLACK_MCP_XOXP_TOKEN",
		Needs:     "npx",
		Setup:     "https://api.slack.com/apps",
		Note:      "needs a user token (xoxp-…), not a bot token: the server searches as the person who signed in. It validates the token at startup, so a wrong or revoked secret shows up as an unavailable tool prefix rather than a 401 on first use. The npm package fetches a platform binary on first run.",
	},
	{
		Name:         "figma",
		Title:        "Figma",
		Summary:      "design nodes, components, styles, images",
		Transport:    TransportHTTP,
		Endpoint:     "https://mcp.figma.com/mcp",
		SecretHeader: "Authorization",
		SecretPrefix: "Bearer ",
		Auth:         AuthOAuth,
		Scopes:       []string{"mcp:connect"},
		Setup:        "https://developers.figma.com/docs/figma-mcp-server/",
		Note:         "the hosted server signs in as the owner and sees every file that account can open. For a static token, write mcp: by hand with `npx -y figma-developer-mcp@0.13.2 --stdio` and env FIGMA_API_KEY.",
	},
	{
		Name:         "sentry",
		Title:        "Sentry",
		Summary:      "issues, events, projects, releases",
		Transport:    TransportHTTP,
		Endpoint:     "https://mcp.sentry.dev/mcp",
		SecretHeader: "Authorization",
		SecretPrefix: "Bearer ",
		Auth:         AuthOAuth,
		Setup:        "https://docs.sentry.io/product/sentry-mcp/",
		Note:         "the hosted server signs in as the owner; narrow it with --scope (org:read, project:write, …) when read-only is enough.",
	},
	{
		Name:         "atlassian",
		Title:        "Jira / Confluence",
		Summary:      "issues, pages, comments, transitions",
		Transport:    TransportHTTP,
		Endpoint:     "https://mcp.atlassian.com/v1/mcp",
		SecretHeader: "Authorization",
		SecretPrefix: "Bearer ",
		Auth:         AuthOAuth,
		Setup:        "https://developer.atlassian.com/platform/remote-mcp-server/",
		Note:         "the hosted server signs in as the owner; which site it may touch follows from the account, not from a parameter.",
	},
	{
		Name:      "brave-search",
		Title:     "Brave Search",
		Summary:   "web and news search, one call per query",
		Transport: TransportStdio,
		Command:   []string{"npx", "-y", "@brave/brave-search-mcp-server@2.2.0", "--transport", "stdio"},
		SecretEnv: "BRAVE_API_KEY",
		Needs:     "npx",
		Setup:     "https://api-dashboard.search.brave.com/app/keys",
		Note:      "the free tier is rate limited per month; a busy agent finds that ceiling.",
	},
}

// notReady is the honest half of the catalog. Each entry says what would have
// to be built (or what the provider would have to offer) before it could be a
// preset, so nobody concludes the list is a todo of transcription work.
var notReady = []NotReady{
	{
		Name:    "google-drive",
		Title:   "Google Drive",
		Why:     "the server reads a Google credentials file and refreshes tokens itself; that is a file-shaped secret, not an env value, so the injection site would be a path the agent can read.",
		DocsURL: "https://github.com/modelcontextprotocol/servers/tree/main/src/gdrive",
	},
	{
		Name:    "postgres",
		Title:   "PostgreSQL",
		Why:     "the server takes its connection string as a command-line argument. lipstick injects secrets only into env and headers, because an argv value is visible in `ps` to every process on the host.",
		DocsURL: "https://github.com/modelcontextprotocol/servers/tree/main/src/postgres",
	},
}

var byName = func() map[string]Preset {
	m := make(map[string]Preset, len(presets))
	for _, p := range presets {
		m[p.Name] = p
	}
	return m
}()

// Lookup returns the preset for a `type:` value.
func Lookup(name string) (Preset, bool) {
	p, ok := byName[name]
	return p, ok
}

// All returns the catalog, sorted by name.
func All() []Preset {
	out := append([]Preset(nil), presets...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Names returns the catalog's type names, sorted. Error messages and
// `lipstick connectors list` both use it, so the set has one source.
func Names() []string {
	out := make([]string, 0, len(presets))
	for _, p := range presets {
		out = append(out, p.Name)
	}
	sort.Strings(out)
	return out
}

// Missing returns the systems that are known but not signable, sorted by name.
func Missing() []NotReady {
	out := append([]NotReady(nil), notReady...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Expand turns a preset connector into the MCP environment compose launches.
//
// The result contains a ${secret:<connector secret>} reference and no value —
// resolution against the credential store happens in compose, so this function
// stays pure and testable, and a resolved value never reaches a struct that is
// hashed or written to disk.
func Expand(c agent.Connector) (agent.MCPEnvironment, error) {
	p, ok := Lookup(c.Type)
	if !ok {
		return agent.MCPEnvironment{}, fmt.Errorf(
			"connector %q: unknown type %q (known: %s)", c.Name, c.Type, strings.Join(Names(), ", "))
	}
	if c.Secret == "" {
		return agent.MCPEnvironment{}, fmt.Errorf("connector %q: secret is required", c.Name)
	}
	ref := "${secret:" + c.Secret + "}"

	switch p.Transport {
	case TransportHTTP:
		if p.Endpoint == "" || p.SecretHeader == "" {
			return agent.MCPEnvironment{}, fmt.Errorf("connector %q: preset %q is not a valid http preset", c.Name, p.Name)
		}
		return agent.MCPEnvironment{
			Transport: TransportHTTP,
			Endpoint:  p.Endpoint,
			Headers:   map[string]string{p.SecretHeader: p.SecretPrefix + ref},
		}, nil

	case TransportStdio:
		if len(p.Command) == 0 || p.SecretEnv == "" {
			return agent.MCPEnvironment{}, fmt.Errorf("connector %q: preset %q is not a valid stdio preset", c.Name, p.Name)
		}
		return agent.MCPEnvironment{
			Transport: TransportStdio,
			Command:   append([]string(nil), p.Command...),
			Env:       map[string]string{p.SecretEnv: p.SecretPrefix + ref},
		}, nil

	default:
		return agent.MCPEnvironment{}, fmt.Errorf(
			"connector %q: preset %q has unknown transport %q", c.Name, p.Name, p.Transport)
	}
}

// ValidateDefinition checks every preset connector in a definition resolves.
//
// It is called where the definition is read, not where it is used, so a typo in
// `type:` fails at load with the known names in the error instead of at the
// first tool call of a live session.
func ValidateDefinition(d agent.Definition) error {
	for _, c := range d.Connectors {
		if c.Type == "" {
			continue // explicit mcp block: agent.Validate already checked it
		}
		if _, err := Expand(c); err != nil {
			return err
		}
	}
	return nil
}

// Launch renders how the preset starts the server, for `connectors show`.
func (p Preset) Launch() string {
	switch p.Transport {
	case TransportHTTP:
		return p.Endpoint + " (streamable HTTP)"
	default:
		return strings.Join(p.Command, " ") + " (stdio)"
	}
}

// SecretSite names where the token lands, for `connectors show` and doctor.
func (p Preset) SecretSite() string {
	switch p.Transport {
	case TransportHTTP:
		return "header " + p.SecretHeader
	default:
		return "env " + p.SecretEnv
	}
}
