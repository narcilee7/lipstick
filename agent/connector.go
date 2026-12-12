package agent

import (
	"fmt"
	"strings"
)

// Budget is a token ceiling. SessionTokens bounds one session's cumulative
// input plus output. DailyTokens bounds the same sum across sessions of this
// agent for one UTC day. Zero means that ceiling is off.
type Budget struct {
	SessionTokens int `yaml:"session_tokens,omitempty" json:"session_tokens,omitempty"`
	DailyTokens   int `yaml:"daily_tokens,omitempty" json:"daily_tokens,omitempty"`
}

// Connector is one system the agent is signed into.
//
// The name is the identity and the tool prefix: a server that exposes
// "create_issue" is called "github__create_issue", which is the string an
// approval rule can match. The secret is a credential-store name, never a
// value. Tools arrive through an MCP server lipstick does not reimplement
// (ADR-0038).
//
// There are two ways to say which server: Type names a preset from the
// connector catalog (ADR-0040), MCP names one explicitly. Both end up as the
// same composed environment; the preset only removes the transcription.
type Connector struct {
	// Name is unique on the definition and must not contain "__".
	Name string `yaml:"name" json:"name"`
	// Type names a preset in the connector catalog (ADR-0040), which supplies
	// the launch spec and the injection site. It is mutually exclusive with
	// MCP: one says "this known system", the other says "this server".
	Type string `yaml:"type,omitempty" json:"type,omitempty"`
	// Secret is the credential-store name whose value this connector injects.
	// With MCP, the definition must reference ${secret:<Secret>} in the env or
	// headers, so the injection site is visible and hashed, and the value is
	// not. With Type, the preset supplies that reference at expansion time.
	Secret string `yaml:"secret" json:"secret"`
	// MCP is the composed server. lipstick launches it and prefixes its tools.
	MCP *MCPEnvironment `yaml:"mcp,omitempty" json:"mcp,omitempty"`
}

// validateConnectors checks identity, the required secret reference, and
// collisions with environment tool prefixes (including the workspace "ws").
func validateConnectors(connectors []Connector, envs []Environment) error {
	taken := map[string]bool{"ws": true}
	for _, e := range envs {
		taken[e.EffectiveName()] = true
	}
	for i, c := range connectors {
		if c.Name == "" {
			return fmt.Errorf("connector #%d: name is required", i+1)
		}
		if containsSeparator(c.Name) {
			return fmt.Errorf("connector %q: name must not contain \"__\" (it is a tool prefix)", c.Name)
		}
		if taken[c.Name] {
			return fmt.Errorf("connector %q: tool prefix collides with another connector or environment", c.Name)
		}
		taken[c.Name] = true
		if c.Secret == "" || strings.ContainsAny(c.Secret, "{}:$") {
			return fmt.Errorf("connector %q: secret must be a credential name, not a reference or a value", c.Name)
		}
		if c.Type != "" {
			// A preset connector: the catalog owns the launch spec, compose
			// owns expansion, and connector.ValidateDefinition owns rejecting
			// a type that does not exist. Here we only refuse the two ways a
			// declaration can be self-contradictory.
			if c.MCP != nil {
				return fmt.Errorf("connector %q: declare either type or mcp, not both", c.Name)
			}
			if containsSeparator(c.Type) || strings.ContainsAny(c.Type, " \t${}") {
				return fmt.Errorf("connector %q: invalid type %q", c.Name, c.Type)
			}
			continue
		}
		if c.MCP == nil || (len(c.MCP.Command) == 0 && c.MCP.Endpoint == "") {
			return fmt.Errorf("connector %q: mcp needs a command or endpoint (or name a preset with type)", c.Name)
		}
		if !connectorInjects(c) {
			return fmt.Errorf("connector %q: ${secret:%s} must appear in mcp env or headers", c.Name, c.Secret)
		}
	}
	return nil
}

// connectorInjects reports whether the declared secret is actually placed
// where the MCP server will see it. A connector that names a secret and then
// never passes it is not signed in.
func connectorInjects(c Connector) bool {
	if c.MCP == nil {
		return false
	}
	for _, v := range c.MCP.Env {
		if valueReferences(v, c.Secret) {
			return true
		}
	}
	for _, v := range c.MCP.Headers {
		if valueReferences(v, c.Secret) {
			return true
		}
	}
	return false
}

// valueReferences reports whether v contains an exact ${secret:name} reference.
// A prefix of the name must not count: ${secret:github_app} is not ${secret:github}.
func valueReferences(v, name string) bool {
	const prefix = "${secret:"
	rest := v
	for {
		i := strings.Index(rest, prefix)
		if i < 0 {
			return false
		}
		rest = rest[i+len(prefix):]
		end := strings.IndexByte(rest, '}')
		if end < 0 {
			return false
		}
		if strings.TrimSpace(rest[:end]) == name {
			return true
		}
		rest = rest[end+1:]
	}
}
