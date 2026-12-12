package connector

import (
	"regexp"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/agent"
)

// The catalog is data, so the rules that make an entry usable have to be
// asserted rather than enforced by a compiler. Each case here is a way a preset
// can look fine in review and fail in a session.
func TestCatalogEntriesAreLaunchable(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range All() {
		t.Run(p.Name, func(t *testing.T) {
			if seen[p.Name] {
				t.Fatalf("duplicate preset name %q", p.Name)
			}
			seen[p.Name] = true

			if p.Name == "" || strings.ContainsAny(p.Name, " \t") || strings.Contains(p.Name, "__") {
				t.Fatalf("name %q is not usable as a tool prefix", p.Name)
			}
			if p.Title == "" || p.Summary == "" || p.Setup == "" {
				t.Fatalf("preset %q is missing title/summary/setup: %+v", p.Name, p)
			}

			switch p.Transport {
			case TransportStdio:
				if len(p.Command) == 0 {
					t.Fatal("stdio preset has no command")
				}
				if p.SecretEnv == "" {
					t.Fatal("stdio preset has no secret env var")
				}
				if p.Endpoint != "" || p.SecretHeader != "" {
					t.Fatal("stdio preset also declares an http surface")
				}
				if p.Needs == "" {
					// Without Needs, doctor cannot tell the owner that npx is
					// missing before the first tool call fails.
					t.Fatal("stdio preset does not say what it needs on PATH")
				}
			case TransportHTTP:
				if p.Endpoint == "" {
					t.Fatal("http preset has no endpoint")
				}
				if p.SecretHeader == "" {
					t.Fatal("http preset has no secret header")
				}
				if len(p.Command) != 0 || p.SecretEnv != "" {
					t.Fatal("http preset also declares a stdio surface")
				}
			default:
				t.Fatalf("unknown transport %q", p.Transport)
			}

			switch p.Auth {
			case "", AuthToken:
				if len(p.Scopes) > 0 {
					t.Fatal("a token preset asks for OAuth scopes nobody will use")
				}
			case AuthOAuth:
				// An interactive sign-in needs a server that hosts it.
				if p.Transport != TransportHTTP {
					t.Fatalf("oauth preset %q launches locally; the sign-in would be for a server this machine runs", p.Name)
				}
				for _, s := range p.Scopes {
					if strings.TrimSpace(s) == "" {
						t.Fatal("oauth preset has an empty scope")
					}
				}
			default:
				t.Fatalf("unknown auth kind %q", p.Auth)
			}
		})
	}
}

// A version that floats is a session that breaks on a Tuesday. Every package a
// preset asks npm to run must be pinned.
func TestNpxPackagesArePinned(t *testing.T) {
	pinned := regexp.MustCompile(`@[0-9]+\.[0-9]+\.[0-9]+`)
	for _, p := range All() {
		if p.Transport != TransportStdio || p.Command[0] != "npx" {
			continue
		}
		var packageArg string
		for _, arg := range p.Command[1:] {
			if !strings.HasPrefix(arg, "-") {
				packageArg = arg
				break
			}
		}
		if packageArg == "" || !pinned.MatchString(packageArg) {
			t.Fatalf("preset %q runs an unpinned package %q", p.Name, packageArg)
		}
	}
}

// Expansion is where the secret name meets the preset's injection site, and the
// only place a definition's identity becomes a launchable server.
func TestExpandPlacesTheSecretReference(t *testing.T) {
	for _, p := range All() {
		t.Run(p.Name, func(t *testing.T) {
			c := agent.Connector{Name: "work", Type: p.Name, Secret: "work-token"}
			got, err := Expand(c)
			if err != nil {
				t.Fatal(err)
			}
			ref := "${secret:work-token}"

			if got.Transport != p.Transport {
				t.Fatalf("transport = %q, want %q", got.Transport, p.Transport)
			}
			switch p.Transport {
			case TransportHTTP:
				if got.Endpoint != p.Endpoint {
					t.Fatalf("endpoint = %q", got.Endpoint)
				}
				value, ok := got.Headers[p.SecretHeader]
				if !ok {
					t.Fatalf("header %q not set: %+v", p.SecretHeader, got.Headers)
				}
				if value != p.SecretPrefix+ref {
					t.Fatalf("header value = %q, want %q", value, p.SecretPrefix+ref)
				}
			case TransportStdio:
				if strings.Join(got.Command, " ") != strings.Join(p.Command, " ") {
					t.Fatalf("command = %v", got.Command)
				}
				if got.Env[p.SecretEnv] != ref {
					t.Fatalf("env[%s] = %q, want %q", p.SecretEnv, got.Env[p.SecretEnv], ref)
				}
			}
		})
	}
}

// A preset connector must not smuggle a literal credential into the structs
// that get hashed into the definition digest or written to a session record.
func TestExpandNeverEmitsAValue(t *testing.T) {
	for _, p := range All() {
		got, err := Expand(agent.Connector{Name: "x", Type: p.Name, Secret: "s"})
		if err != nil {
			t.Fatal(err)
		}
		fields := []string{got.Endpoint}
		fields = append(fields, got.Command...)
		for _, v := range got.Env {
			fields = append(fields, v)
		}
		for _, v := range got.Headers {
			fields = append(fields, v)
		}
		for _, f := range fields {
			if strings.Contains(f, "sk_") || strings.Contains(f, "ntn_") || strings.Contains(f, "xoxp-") {
				t.Fatalf("preset %q expansion looks like it contains a literal token: %q", p.Name, f)
			}
		}
	}
}

func TestExpandRejectsUnknownTypeByName(t *testing.T) {
	_, err := Expand(agent.Connector{Name: "mine", Type: "notasystem", Secret: "s"})
	if err == nil {
		t.Fatal("unknown type was expanded")
	}
	// The error has to be actionable from the terminal where it appears.
	if !strings.Contains(err.Error(), "notasystem") || !strings.Contains(err.Error(), "github") {
		t.Fatalf("error does not name the unknown type and the known ones: %v", err)
	}
}

func TestExpandRequiresASecretName(t *testing.T) {
	if _, err := Expand(agent.Connector{Name: "github", Type: "github"}); err == nil {
		t.Fatal("expanded a connector without a secret name")
	}
}

func TestValidateDefinitionChecksOnlyPresetConnectors(t *testing.T) {
	explicit := agent.Definition{Connectors: []agent.Connector{{
		Name:   "local",
		Secret: "local",
		MCP: &agent.MCPEnvironment{
			Command: []string{"local-mcp"},
			Env:     map[string]string{"TOKEN": "${secret:local}"},
		},
	}}}
	if err := ValidateDefinition(explicit); err != nil {
		t.Fatalf("explicit mcp connector was re-validated as a preset: %v", err)
	}

	bad := agent.Definition{Connectors: []agent.Connector{{Name: "github", Type: "gihub", Secret: "github"}}}
	if err := ValidateDefinition(bad); err == nil {
		t.Fatal("a typo in type was accepted")
	}
}

// The not-ready list exists so the boundary is legible. An entry without a
// reason is worse than no entry: it looks like a feature that rotted.
func TestNotReadyExplainsItself(t *testing.T) {
	for _, m := range Missing() {
		if strings.TrimSpace(m.Why) == "" {
			t.Fatalf("%q is listed as not ready without a reason", m.Name)
		}
		if m.DocsURL == "" {
			t.Fatalf("%q is listed as not ready without a docs URL", m.Name)
		}
		if _, ok := Lookup(m.Name); ok {
			t.Fatalf("%q is both a preset and not ready", m.Name)
		}
	}
}

func TestPresetRenderingIsNonEmpty(t *testing.T) {
	for _, p := range All() {
		if p.Launch() == "" || p.SecretSite() == "" {
			t.Fatalf("preset %q renders an empty launch or secret site", p.Name)
		}
	}
}

// The default is the provider's hosted endpoint whenever one accepts a static
// token; a local server is a fallback, not a preference. Two things follow, and
// both used to be possible to drift into by accident:
//
//   - an http preset must not ask for anything on the machine;
//   - a local preset must not reach for a container runtime (an image pull and a
//     daemon between the agent and its tool is a tax every session pays).
func TestHostedEndpointsArePreferredAndContainersAreNot(t *testing.T) {
	containers := map[string]bool{"docker": true, "podman": true, "nerdctl": true}
	for _, p := range All() {
		t.Run(p.Name, func(t *testing.T) {
			if p.Transport == TransportHTTP && p.Needs != "" {
				t.Fatalf("http preset %q needs %q locally", p.Name, p.Needs)
			}
			if len(p.Command) > 0 && containers[p.Command[0]] {
				t.Fatalf("preset %q launches a container by default; the local form belongs in mcp: by hand", p.Name)
			}
			// A provider that has a hosted server but cannot take a static
			// token must say so, otherwise the npx command looks arbitrary.
			if p.Hosted != "" && !strings.Contains(p.Note, "OAuth") {
				t.Fatalf("preset %q has a hosted endpoint (%s) but does not explain why it launches locally", p.Name, p.Hosted)
			}
			// An OAuth preset is hosted by definition: an interactive sign-in
			// against a process this machine spawned would be signing in to
			// something lipstick started, which is not the owner's account.
			if p.Auth == AuthOAuth && p.Needs != "" {
				t.Fatalf("oauth preset %q needs %q locally", p.Name, p.Needs)
			}
		})
	}
}
