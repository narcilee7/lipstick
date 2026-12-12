// Package modelgw is the model gateway: a separate artifact with a separate
// traffic direction from lipstick.
//
// lipstick carries people talking to agents (low frequency, stateful, approval
// gated). This module carries agents talking to model providers (high
// frequency, stateless, large streaming payloads, its own failure domain and
// scaling unit). They share no session state, no policy and no reason to be one
// process (ADR-0005).
//
// The gateway logic itself is not written here: provider normalization, key
// pools, weighted selection, retries and streaming assembly come from
// github.com/maximhq/bifrost/core. This package owns only
//
//   - the config shape lipstick operators write,
//   - the OpenAI-compatible HTTP surface a harness expects,
//   - and the honest errors for what it does not yet translate.
package modelgw

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
)

// Config is the whole gateway configuration. It is deliberately small: an
// endpoint is a provider plus keys, and lipstick only ever needs to be told the
// resulting URL.
type Config struct {
	// Listen is the address the gateway binds, e.g. "127.0.0.1:8787".
	Listen string `json:"listen"`
	// DefaultProvider resolves models written without a "provider/" prefix
	// ("gpt-4o" vs "openai/gpt-4o").
	DefaultProvider string `json:"default_provider"`
	// AuthToken, when set, is required as "Authorization: Bearer <token>".
	// Empty means no auth — acceptable only on loopback.
	AuthToken string `json:"auth_token"`
	// Providers is the upstream list.
	Providers []ProviderConfig `json:"providers"`
}

// ProviderConfig is one upstream provider and its keys.
type ProviderConfig struct {
	// Name must be a provider identifier the underlying gateway knows
	// ("openai", "anthropic", "azure", "ollama", ...).
	Name string `json:"name"`
	// BaseURL overrides the provider endpoint (self-hosted, proxy, or a test
	// double).
	BaseURL string `json:"base_url"`
	// Models is the allowlist for this provider's keys; empty means all.
	Models []string `json:"models"`
	// Keys is the key pool. Multiple keys are load balanced by weight.
	Keys []KeyConfig `json:"keys"`
}

// KeyConfig is one credential in a provider's pool.
type KeyConfig struct {
	// Name identifies the key in logs and usage records (never the value).
	Name string `json:"name"`
	// Value is the secret. "env.NAME" and "vault.path/to/secret" reference
	// forms are resolved by the underlying gateway, so secrets never have to
	// be written into this file.
	Value string `json:"value"`
	// Weight biases selection among a provider's keys. Zero means 1.
	Weight float64 `json:"weight"`
	// Models optionally narrows which models this key may serve.
	Models []string `json:"models"`
}

// LoadConfig reads JSON config from r.
func LoadConfig(r io.Reader) (*Config, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields() // a typo in a key name must fail, not be ignored
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("modelgw: parse config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate rejects configurations that would fail later, in production, on the
// first request.
func (c *Config) Validate() error {
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8787"
	}
	if len(c.Providers) == 0 {
		return errors.New("modelgw: at least one provider is required")
	}
	seen := make(map[string]bool, len(c.Providers))
	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Name == "" {
			return fmt.Errorf("modelgw: providers[%d]: name is required", i)
		}
		if seen[p.Name] {
			return fmt.Errorf("modelgw: duplicate provider %q", p.Name)
		}
		seen[p.Name] = true
		if len(p.Keys) == 0 {
			return fmt.Errorf("modelgw: provider %q has no keys", p.Name)
		}
		for j := range p.Keys {
			k := &p.Keys[j]
			if k.Value == "" {
				return fmt.Errorf("modelgw: provider %q keys[%d]: value is required (use \"env.NAME\")", p.Name, j)
			}
			if k.Weight == 0 {
				k.Weight = 1
			}
			if k.Weight < 0 {
				return fmt.Errorf("modelgw: provider %q keys[%d]: weight must be positive", p.Name, j)
			}
			if k.Name == "" {
				k.Name = fmt.Sprintf("%s-key-%d", p.Name, j+1)
			}
		}
	}
	if c.DefaultProvider == "" {
		c.DefaultProvider = c.Providers[0].Name
	}
	if !seen[c.DefaultProvider] {
		return fmt.Errorf("modelgw: default_provider %q is not configured", c.DefaultProvider)
	}
	// A token-less gateway must not listen beyond loopback: without auth, an
	// internet-reachable endpoint is an open bar tab.
	if c.AuthToken == "" && !isLoopback(c.Listen) {
		return fmt.Errorf("modelgw: auth_token is required when listen %q is not loopback", c.Listen)
	}
	return nil
}

// Provider returns a provider config by name.
func (c *Config) Provider(name string) (ProviderConfig, bool) {
	for _, p := range c.Providers {
		if p.Name == name {
			return p, true
		}
	}
	return ProviderConfig{}, false
}

// isLoopback reports whether a listen address is reachable only from this
// machine.
func isLoopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		host = listen
	}
	host = strings.Trim(host, "[]")
	switch host {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

// providerNames lists configured provider names, for the health endpoint.
func (c *Config) providerNames() []string {
	out := make([]string, 0, len(c.Providers))
	for _, p := range c.Providers {
		out = append(out, p.Name)
	}
	return out
}
