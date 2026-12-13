// Package agentfile parses and writes agent definition files.
//
// It is separate from package agent on purpose: agent holds the contract types
// (pure, no third-party imports, safe to embed), while reading a file needs a
// YAML parser. Keeping the parser here means the invariant "contract packages
// carry no third-party dependencies" stays true and checkable.
package agentfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/connector"
)

// definitionFiles are the names looked up in a definition directory, in order.
var definitionFiles = []string{"agent.yaml", "agent.yml", "agent.json"}

// Load reads a definition from dir, or from dir/agent.yaml.
func Load(dir string) (agent.Definition, error) {
	if dir == "" {
		return agent.Definition{}, errors.New("agent: definition directory is required")
	}
	path, err := findDefinition(dir)
	if err != nil {
		return agent.Definition{}, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return agent.Definition{}, fmt.Errorf("agent: read %s: %w", path, err)
	}
	var def agent.Definition
	if strings.HasSuffix(path, ".json") {
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&def); err != nil {
			return agent.Definition{}, fmt.Errorf("agent: parse %s: %w", path, err)
		}
	} else {
		dec := yaml.NewDecoder(strings.NewReader(string(data)))
		dec.KnownFields(true) // a typo in a field name must fail, not be ignored
		if err := dec.Decode(&def); err != nil {
			return agent.Definition{}, fmt.Errorf("agent: parse %s: %w", path, err)
		}
	}
	def.Dir = filepath.Dir(path)
	if err := def.Validate(); err != nil {
		return agent.Definition{}, err
	}
	// Preset connectors are checked where the definition is read, so a typo in
	// `type:` names the known types immediately instead of failing at the first
	// tool call of a live session (ADR-0040).
	if err := connector.ValidateDefinition(def); err != nil {
		return agent.Definition{}, err
	}
	return def, nil
}

// Save writes the definition back to its directory as agent.yaml. It is a
// function rather than a method because serializing needs the YAML package, and
// package agent must stay dependency-free.
func Save(d agent.Definition) error {
	if d.Dir == "" {
		return errors.New("agent: definition has no directory")
	}
	data, err := yaml.Marshal(d)
	if err != nil {
		return fmt.Errorf("agent: marshal: %w", err)
	}
	if err := os.WriteFile(filepath.Join(d.Dir, "agent.yaml"), data, 0o644); err != nil {
		return fmt.Errorf("agent: write: %w", err)
	}
	return nil
}

func findDefinition(dir string) (string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("agent: %q: %w", dir, err)
	}
	if !info.IsDir() {
		return dir, nil // an explicit file path
	}
	for _, name := range definitionFiles {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("agent: no definition file in %q (looked for %s)", dir, strings.Join(definitionFiles, ", "))
}
