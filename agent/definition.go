// Package agent holds the declarative definition of an agent: who it is, which
// engine runs it, and which world it operates in.
//
// A definition is a document, not code and not a workflow. It says what the agent
// has (persona, skills, knowledge, model, policy), never what it does step by
// step — that is the harness's business (see documents/vision/vision-first.md).
package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/lipstick-dev/lipstick/sandbox"
)

// Definition file names, in lookup order.
var definitionFiles = []string{"agent.yaml", "agent.yml", "agent.json"}

// APIVersionV1 is the current definition schema version.
const APIVersionV1 = "v1"

// SchemaVersion returns the effective apiVersion (empty means v1).
func (d Definition) SchemaVersion() string {
	if d.APIVersion == "" {
		return APIVersionV1
	}
	return d.APIVersion
}

// ApprovalsMode is the definition-level default for the approval boundary.
// It constrains consequences, not paths, so it belongs in the definition.
type ApprovalsMode string

const (
	// ApprovalsAsk escalates every sensitive action to a human.
	ApprovalsAsk ApprovalsMode = "ask"
	// ApprovalsDeny refuses sensitive actions without asking.
	ApprovalsDeny ApprovalsMode = "deny"
	// ApprovalsAllow lets the harness decide, recording outcomes only.
	ApprovalsAllow ApprovalsMode = "allow"
)

// ApprovalPolicy is the deterministic rule layer over Approvals.
//
// Matching is prefix-based on the command/tool title a human would see, which
// is the only stable thing across engines (Codex sends a command line, tools
// send a title). Entries are literal prefixes, not regexes: a policy language
// nobody can read is a policy nobody can audit.
type ApprovalPolicy struct {
	// Allow lists title prefixes that may run without asking.
	Allow []string `yaml:"allow,omitempty" json:"allow,omitempty"`
	// Deny lists title prefixes refused without asking. Deny wins over allow.
	Deny []string `yaml:"deny,omitempty" json:"deny,omitempty"`
}

// Isolation modes.
const (
	// IsolationAmbient (default) lets the engine load its own configuration:
	// user-level instructions, hooks, plugins, and keychain/OAuth auth. The
	// agent sees the world its owner already set up.
	IsolationAmbient = "ambient"
	// IsolationStrict turns the engine's ambient discovery off (Claude Code's
	// --bare) so only what the binder injects is present. The cost is real:
	// CLAUDE.md auto-discovery stops too, and auth is restricted to
	// ANTHROPIC_API_KEY / apiKeyHelper.
	IsolationStrict = "strict"
)

// Definition is one agent.
type Definition struct {
	// APIVersion pins the definition schema. Empty means "v1" (the only
	// version so far); an unknown version fails to load rather than being
	// interpreted with the wrong field semantics.
	APIVersion string `yaml:"apiVersion,omitempty" json:"apiVersion,omitempty"`
	// Name identifies the agent across sessions and harnesses.
	Name string `yaml:"name" json:"name"`
	// Harness is the engine that runs it (pi, codex, claude, fake).
	Harness string `yaml:"harness" json:"harness"`
	// Model is the preferred model, passed to the harness. Empty means the
	// harness default. lipstick records it; it never proxies model traffic.
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
	// Workspace is where the agent's world lives. Relative paths resolve
	// against the state directory, not the process cwd, so a session's files
	// do not depend on where it was started from.
	Workspace string `yaml:"workspace,omitempty" json:"workspace,omitempty"`
	// Env is extra environment for the harness process.
	Env map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	// Approvals is the default boundary for this agent.
	Approvals ApprovalsMode `yaml:"approvals,omitempty" json:"approvals,omitempty"`
	// ApprovalPolicy refines that boundary with deterministic rules. Rules
	// run before the mode, and deny beats allow (ADR-0027).
	ApprovalPolicy *ApprovalPolicy `yaml:"approval_policy,omitempty" json:"approval_policy,omitempty"`
	// Isolation trades the engine's ambient configuration against
	// determinism. See IsolationAmbient / IsolationStrict.
	Isolation string `yaml:"isolation,omitempty" json:"isolation,omitempty"`
	// Sandbox is the session-level sandbox policy. Absent means "let the
	// engine decide"; present means lipstick enforces it and refuses to run
	// unenforced (architecture §9.2, ADR-0009).
	Sandbox *sandbox.Policy `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`
	// Environments are additional capability sources (browser, SSH, MCP,
	// computer use). The workspace itself is always available.
	Environments []Environment `yaml:"environments,omitempty" json:"environments,omitempty"`

	// Dir is where the definition was loaded from. Not serialized: it is
	// provenance, and it is what resources/ and the binder read.
	Dir string `yaml:"-" json:"-"`
}

// Load reads a definition from dir, or from dir/agent.yaml.
func Load(dir string) (Definition, error) {
	if dir == "" {
		return Definition{}, errors.New("agent: definition directory is required")
	}
	path, err := findDefinition(dir)
	if err != nil {
		return Definition{}, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return Definition{}, fmt.Errorf("agent: read %s: %w", path, err)
	}
	var def Definition
	if strings.HasSuffix(path, ".json") {
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&def); err != nil {
			return Definition{}, fmt.Errorf("agent: parse %s: %w", path, err)
		}
	} else {
		dec := yaml.NewDecoder(strings.NewReader(string(data)))
		dec.KnownFields(true) // a typo in a field name must fail, not be ignored
		if err := dec.Decode(&def); err != nil {
			return Definition{}, fmt.Errorf("agent: parse %s: %w", path, err)
		}
	}
	def.Dir = filepath.Dir(path)
	if err := def.Validate(); err != nil {
		return Definition{}, err
	}
	return def, nil
}

// Save writes the definition back to its directory as agent.yaml. It exists so
// tooling (init, edit) does not hand-serialize.
func (d Definition) Save() error {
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

// Validate rejects definitions that would fail later, mid-run.
func (d Definition) Validate() error {
	if d.Name == "" {
		return errors.New("agent: name is required")
	}
	switch d.APIVersion {
	case "", APIVersionV1:
	default:
		return fmt.Errorf("agent: unknown apiVersion %q (want %q)", d.APIVersion, APIVersionV1)
	}
	if d.Harness == "" {
		return errors.New("agent: harness is required")
	}
	switch d.Approvals {
	case "", ApprovalsAsk, ApprovalsDeny, ApprovalsAllow:
	default:
		return fmt.Errorf("agent: unknown approvals mode %q (want ask, deny or allow)", d.Approvals)
	}
	switch d.Isolation {
	case "", IsolationAmbient, IsolationStrict:
	default:
		return fmt.Errorf("agent: unknown isolation %q (want ambient or strict)", d.Isolation)
	}
	for k := range d.Env {
		if k == "" || strings.Contains(k, "=") {
			return fmt.Errorf("agent: invalid env name %q", k)
		}
	}
	if d.Sandbox != nil {
		if err := d.Sandbox.Validate(); err != nil {
			return fmt.Errorf("agent: sandbox: %w", err)
		}
	}
	if err := ValidateEnvironments(d.Environments); err != nil {
		return fmt.Errorf("agent: %w", err)
	}
	if d.ApprovalPolicy != nil {
		for _, p := range append(append([]string{}, d.ApprovalPolicy.Allow...), d.ApprovalPolicy.Deny...) {
			if strings.TrimSpace(p) == "" {
				return errors.New("agent: approval_policy entries must not be empty")
			}
		}
	}
	return nil
}

// IsolationMode returns the effective isolation, defaulting to ambient.
func (d Definition) IsolationMode() string {
	if d.Isolation == "" {
		return IsolationAmbient
	}
	return d.Isolation
}

// ApprovalsMode returns the effective approvals mode, defaulting to ask.
func (d Definition) ApprovalsMode() ApprovalsMode {
	if d.Approvals == "" {
		return ApprovalsAsk
	}
	return d.Approvals
}

// Digest identifies this exact configuration, for recording on the session.
//
// Without it, "which configuration was this conversation running?" becomes
// unanswerable the moment the definition is edited.
func (d Definition) Digest() string {
	h := sha256.New()
	fmt.Fprintf(h, "api=%s\nname=%s\nharness=%s\nmodel=%s\nworkspace=%s\napprovals=%s\nisolation=%s\n",
		d.SchemaVersion(), d.Name, d.Harness, d.Model, d.Workspace, d.ApprovalsMode(), d.IsolationMode())
	keys := make([]string, 0, len(d.Env))
	for k := range d.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(h, "env:%s=%s\n", k, d.Env[k])
	}
	if d.Sandbox == nil {
		fmt.Fprint(h, "sandbox:none\n")
	} else if data, err := json.Marshal(d.Sandbox); err == nil {
		fmt.Fprintf(h, "sandbox:%s\n", data)
	}
	if len(d.Environments) > 0 {
		if data, err := json.Marshal(d.Environments); err == nil {
			fmt.Fprintf(h, "environments:%s\n", data)
		}
	}
	if d.ApprovalPolicy != nil {
		if data, err := json.Marshal(d.ApprovalPolicy); err == nil {
			fmt.Fprintf(h, "approval_policy:%s\n", data)
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// IsStrict reports whether the definition asks for strict isolation.
func (d Definition) IsStrict() bool { return d.Isolation == IsolationStrict }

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
