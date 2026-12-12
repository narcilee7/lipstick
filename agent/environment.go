package agent

// Environments are capability sources the agent can act on beyond its own
// workspace: a browser, a remote shell, or any external MCP server (which is
// how "computer use" arrives without lipstick re-implementing it).
//
// The definition declares *what* is available. Construction stays in the
// drivers (environment/browser, environment/ssh, environment/toolsource), so a
// new source is a driver plus a config block, not a new framework concept
// (ADR-0003, ADR-0024).

import "fmt"

// Harness placement requests (ADR-0031). They describe where the *harness*
// should run relative to this environment, not where the tool bridge runs.
const (
	PlacementLocal     = "local"
	PlacementContainer = "container"
	PlacementSSH       = "ssh"
)

// Environment kinds.
const (
	EnvBrowser  = "browser"
	EnvSSH      = "ssh"
	EnvMCP      = "mcp"
	EnvComputer = "computer" // preset for a computer-use MCP server
)

// Environment is one declared capability source.
type Environment struct {
	// Kind is browser | ssh | mcp | computer.
	Kind string `yaml:"kind" json:"kind"`
	// Name is the instance name and tool prefix; must be unique per agent and
	// must not contain "__" (the MCP tool separator).
	Name string `yaml:"name,omitempty" json:"name,omitempty"`

	// Placement, when set, asks the session's harness to run with the world:
	// local (default), container (image must contain the harness), or ssh
	// (not implemented — refused rather than silently run remotely).
	Placement string `yaml:"placement,omitempty" json:"placement,omitempty"`
	// Image is the container image for PlacementContainer.
	Image string `yaml:"image,omitempty" json:"image,omitempty"`

	Browser  *BrowserEnvironment  `yaml:"browser,omitempty" json:"browser,omitempty"`
	SSH      *SSHEnvironment      `yaml:"ssh,omitempty" json:"ssh,omitempty"`
	MCP      *MCPEnvironment      `yaml:"mcp,omitempty" json:"mcp,omitempty"`
	Computer *ComputerEnvironment `yaml:"computer,omitempty" json:"computer,omitempty"`
}

// BrowserEnvironment drives a local or attached Chrome over CDP.
type BrowserEnvironment struct {
	// CDPURL attaches to an existing DevTools endpoint; empty launches Chrome.
	CDPURL string `yaml:"cdp_url,omitempty" json:"cdp_url,omitempty"`
	// ExecPath is the Chrome/Chromium binary.
	ExecPath string `yaml:"exec_path,omitempty" json:"exec_path,omitempty"`
	// Visible shows the window (the default is headless).
	Visible bool `yaml:"visible,omitempty" json:"visible,omitempty"`
	// NoSandbox disables Chrome's own sandbox (needed in unprivileged
	// containers; prefer lipstick's sandbox).
	NoSandbox bool `yaml:"no_sandbox,omitempty" json:"no_sandbox,omitempty"`
}

// SSHEnvironment is a remote workspace driven by x/crypto/ssh.
type SSHEnvironment struct {
	Addr string `yaml:"addr" json:"addr"` // host or host:port
	User string `yaml:"user" json:"user"`
	// KeyFile is a private key path. Agent auth ($SSH_AUTH_SOCK) is used when
	// the key file is empty.
	KeyFile string `yaml:"key_file,omitempty" json:"key_file,omitempty"`
	// KnownHostsFile defaults to ~/.ssh/known_hosts. Never trust blindly.
	KnownHostsFile string `yaml:"known_hosts_file,omitempty" json:"known_hosts_file,omitempty"`
	// Root is the remote workspace root; defaults to ".".
	Root string `yaml:"root,omitempty" json:"root,omitempty"`
}

// MCPEnvironment composes an external MCP server as a capability source. This
// is the composition path for anything lipstick should not re-implement
// (computer use, cloud APIs, domain tools).
type MCPEnvironment struct {
	// Transport is "stdio" (default) or "http".
	Transport string            `yaml:"transport,omitempty" json:"transport,omitempty"`
	Command   []string          `yaml:"command,omitempty" json:"command,omitempty"`
	Env       map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Endpoint  string            `yaml:"endpoint,omitempty" json:"endpoint,omitempty"`
	Headers   map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
}

// ComputerEnvironment is a preset over a computer-use MCP server. The default
// is Playwright MCP: browser computer use (screenshot, click, type) comes from
// that server, not from lipstick.
type ComputerEnvironment struct {
	// Package is the MCP server package; defaults to @playwright/mcp@latest.
	Package string `yaml:"package,omitempty" json:"package,omitempty"`
	// Headless defaults to true.
	Headless *bool  `yaml:"headless,omitempty" json:"headless,omitempty"`
	CDPURL   string `yaml:"cdp_url,omitempty" json:"cdp_url,omitempty"`
	// OutputDir is where screenshots/traces land; defaults to a temp dir.
	OutputDir string `yaml:"output_dir,omitempty" json:"output_dir,omitempty"`
	// ExtraArgs are appended verbatim.
	ExtraArgs []string `yaml:"extra_args,omitempty" json:"extra_args,omitempty"`
}

// ValidateEnvironment checks one declaration. It does not construct drivers.
func (e Environment) Validate() error {
	switch e.Placement {
	case "", PlacementLocal, PlacementContainer, PlacementSSH:
	default:
		return fmt.Errorf("environment %q: unknown placement %q (want local, container or ssh)", e.Name, e.Placement)
	}
	switch e.Kind {
	case EnvBrowser:
		if e.Browser == nil {
			return fmt.Errorf("environment %q: browser config is required", e.Name)
		}
	case EnvSSH:
		if e.SSH == nil || e.SSH.Addr == "" || e.SSH.User == "" {
			return fmt.Errorf("environment %q: ssh needs addr and user", e.Name)
		}
	case EnvMCP:
		if e.MCP == nil {
			return fmt.Errorf("environment %q: mcp config is required", e.Name)
		}
		if len(e.MCP.Command) == 0 && e.MCP.Endpoint == "" {
			return fmt.Errorf("environment %q: mcp needs a command or endpoint", e.Name)
		}
	case EnvComputer:
		if e.Computer == nil {
			e.Computer = &ComputerEnvironment{}
		}
	default:
		return fmt.Errorf("environment %q: unknown kind %q (want browser, ssh, mcp or computer)", e.Name, e.Kind)
	}
	return nil
}

// ValidateEnvironments checks names, duplicates and per-kind requirements.
func ValidateEnvironments(envs []Environment) error {
	seen := make(map[string]bool, len(envs))
	for i, e := range envs {
		if e.Name == "" {
			return fmt.Errorf("environment #%d (%s): name is required", i+1, e.Kind)
		}
		if seen[e.Name] {
			return fmt.Errorf("environment %q: duplicate name", e.Name)
		}
		seen[e.Name] = true
		if e.Kind == EnvMCP || e.Kind == EnvComputer {
			if containsSeparator(e.Name) {
				return fmt.Errorf("environment %q: name must not contain \"__\" (it is a tool prefix)", e.Name)
			}
		}
		if err := e.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func containsSeparator(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '_' && s[i+1] == '_' {
			return true
		}
	}
	return false
}

// EffectiveName is the tool prefix the environment occupies.
func (e Environment) EffectiveName() string {
	if e.Name != "" {
		return e.Name
	}
	return e.Kind
}
