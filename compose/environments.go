package compose

// Declared environments become drivers here. This is the only place that maps
// definition data onto concrete packages; the tool plane below just opens and
// binds whatever it is given.
//
// Composition rule (ADR-0003/0024): browser use is chromedp, remote shells are
// x/crypto/ssh, and computer use is a computer-use MCP server (Playwright MCP by
// default). lipstick does not re-implement screenshots or input dispatch.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/credential"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/browser"
	"github.com/lipstick-dev/lipstick/environment/ssh"
	"github.com/lipstick-dev/lipstick/environment/toolsource"
	"github.com/lipstick-dev/lipstick/redact"
)

func buildEnvironments(def agent.Definition, secrets credential.Store, red *redact.Redactor) ([]environment.Environment, error) {
	out := make([]environment.Environment, 0, len(def.Environments))
	for _, decl := range def.Environments {
		name := decl.EffectiveName()
		switch decl.Kind {
		case agent.EnvBrowser:
			b := decl.Browser
			if b == nil {
				b = &agent.BrowserEnvironment{}
			}
			out = append(out, browser.New(browser.Options{
				Name:       name,
				CDPURL:     b.CDPURL,
				ExecPath:   b.ExecPath,
				Visible:    b.Visible,
				NoSandbox:  b.NoSandbox,
				ToolPrefix: name,
			}))

		case agent.EnvSSH:
			s := decl.SSH
			methods, err := sshAuth(s)
			if err != nil {
				return nil, fmt.Errorf("environment %q: %w", name, err)
			}
			hostKey, err := ssh.HostKey(s.KnownHostsFile)
			if err != nil {
				return nil, fmt.Errorf("environment %q: %w", name, err)
			}
			out = append(out, ssh.New(ssh.Options{
				Name:            name,
				Addr:            s.Addr,
				User:            s.User,
				Auth:            methods,
				HostKeyCallback: hostKey,
				Root:            s.Root,
				ToolPrefix:      name,
			}))

		case agent.EnvMCP:
			mcpEnv, envSecrets, err := credential.ResolveTracked(context.Background(), decl.MCP.Env, secrets)
			if err != nil {
				return nil, fmt.Errorf("environment %q: %w", name, err)
			}
			registerSecrets(red, envSecrets)
			headers, headersFunc, err := mcpHeaders(name, decl.MCP, secrets, red, "check the credential this environment references")
			if err != nil {
				return nil, fmt.Errorf("environment %q: %w", name, err)
			}
			out = append(out, toolsource.New(toolsource.Options{
				Name:   name,
				Source: mcpSource(name, decl.MCP, mcpEnv, headers, headersFunc),
			}))

		case agent.EnvComputer:
			c := decl.Computer
			if c == nil {
				c = &agent.ComputerEnvironment{}
			}
			out = append(out, toolsource.New(toolsource.Options{
				Name:   name,
				Source: computerSource(name, c),
			}))

		default:
			return nil, fmt.Errorf("environment %q: unknown kind %q", name, decl.Kind)
		}
	}
	connected, err := buildConnectors(def, secrets, red)
	if err != nil {
		return nil, err
	}
	return append(out, connected...), nil
}

func mcpSource(name string, cfg *agent.MCPEnvironment, env, headers map[string]string, headersFunc func(context.Context) (map[string]string, error)) environment.ToolSource {
	return environment.ToolSource{
		Name:        name,
		Transport:   mcpTransport(cfg),
		Command:     cfg.Command,
		Env:         env,
		Endpoint:    cfg.Endpoint,
		Headers:     headers,
		HeadersFunc: headersFunc,
	}
}

// mcpTransport defaults to stdio, the transport every MCP server supports.
func mcpTransport(cfg *agent.MCPEnvironment) string {
	if cfg.Transport == "" {
		return "stdio"
	}
	return cfg.Transport
}

// computerSource is the Playwright MCP preset. The server owns the actual
// screenshot/click/type loop; lipstick only launches it and exposes its tools.
func computerSource(name string, cfg *agent.ComputerEnvironment) environment.ToolSource {
	pkg := cfg.Package
	if pkg == "" {
		pkg = "@playwright/mcp@latest"
	}
	headless := cfg.Headless == nil || *cfg.Headless
	output := cfg.OutputDir
	if output == "" {
		output = filepath.Join(os.TempDir(), "lipstick-computer-"+name)
	}
	args := []string{"-y", pkg}
	if headless {
		args = append(args, "--headless")
	}
	if cfg.CDPURL != "" {
		args = append(args, "--cdp-endpoint", cfg.CDPURL)
	}
	args = append(args, "--output-dir", output)
	args = append(args, cfg.ExtraArgs...)
	return environment.ToolSource{
		Name:      name,
		Transport: "stdio",
		Command:   append([]string{"npx"}, args...),
	}
}
