// Package mcpclient is the outbound half of the Capability Bridge: it connects
// to upstream MCP servers and registers their tools in lipstick's capability
// registry, so a harness can call an external tool through lipstick's own
// ingress without ever knowing that server exists.
//
// Protocol work is the SDK's (github.com/modelcontextprotocol/go-sdk); this
// package owns connection lifecycle, tool naming and the mapping onto
// capability.Tool / capability.Result.
package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/internal/process"
)

// Transport names accepted by a ServerConfig.
const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
)

// ServerConfig describes one upstream MCP server.
type ServerConfig struct {
	// Name prefixes every imported tool, so two servers exposing "search"
	// do not collide in one registry.
	Name string
	// Transport is TransportStdio or TransportHTTP.
	Transport string
	// Command is the argv to spawn for stdio transport.
	Command []string
	// Endpoint is the URL for streamable HTTP transport.
	Endpoint string
	// WorkDir is the working directory of a stdio server process.
	WorkDir string
	// Env, when non-nil, replaces the environment of a stdio server process.
	Env map[string]string
	// Headers are attached to every request of a streamable HTTP server.
	Headers map[string]string
	// HeadersFunc supplies the headers for each request instead of a fixed
	// map. It exists because a credential can outlive its token: an OAuth
	// connector's access token expires mid-session, and a long-lived MCP
	// connection must not carry the dead one. Resolving per request means the
	// credential store (and its refresh) is consulted again each time.
	//
	// When both are set, HeadersFunc wins.
	HeadersFunc func(ctx context.Context) (map[string]string, error)
}

// Validate checks a server config.
func (c ServerConfig) Validate() error {
	if c.Name == "" {
		return errors.New("mcpclient: name is required")
	}
	if strings.Contains(c.Name, "__") {
		// The separator must not appear in the prefix, or imported names
		// become ambiguous.
		return fmt.Errorf("mcpclient: name %q must not contain %q", c.Name, toolSeparator)
	}
	switch c.Transport {
	case TransportStdio:
		if len(c.Command) == 0 {
			return fmt.Errorf("mcpclient: server %q: command is required for stdio", c.Name)
		}
	case TransportHTTP:
		if c.Endpoint == "" {
			return fmt.Errorf("mcpclient: server %q: endpoint is required for http", c.Name)
		}
	case "":
		return fmt.Errorf("mcpclient: server %q: transport is required", c.Name)
	default:
		return fmt.Errorf("mcpclient: server %q: unknown transport %q", c.Name, c.Transport)
	}
	return nil
}

// toolSeparator joins prefix and upstream tool name: "github__search_issues".
// Double underscore keeps it inside MCP's allowed name characters and is very
// unlikely to appear in a tool name.
const toolSeparator = "__"

// Bridge is one live connection to an upstream MCP server whose tools have been
// registered in a capability registry.
type Bridge struct {
	name     string
	session  *sdkmcp.ClientSession
	registry *capability.Registry

	mu     sync.Mutex
	tools  []string // fully qualified names registered by this bridge
	closed bool
}

// Connect dials an upstream server, imports its tools and registers them.
//
// Imported tools declare SourceMCP so they can be revoked as a group when the
// upstream disconnects.
func Connect(ctx context.Context, reg *capability.Registry, cfg ServerConfig) (*Bridge, error) {
	if reg == nil {
		return nil, errors.New("mcpclient: registry is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	transport, err := transportFor(cfg)
	if err != nil {
		return nil, err
	}
	return ConnectTransport(ctx, reg, cfg.Name, transport)
}

// ConnectTransport is Connect with an explicit transport, which is how tests
// attach an in-memory server without spawning a process.
func ConnectTransport(ctx context.Context, reg *capability.Registry, name string, transport sdkmcp.Transport) (*Bridge, error) {
	client := sdkmcp.NewClient(&sdkmcp.Implementation{
		Name:    "lipstick",
		Version: "dev",
	}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("mcpclient: connect %s: %w", name, err)
	}

	b := &Bridge{name: name, session: session, registry: reg}
	if err := b.importTools(ctx); err != nil {
		_ = session.Close()
		return nil, err
	}
	return b, nil
}

// importTools lists the upstream catalog and registers each tool.
func (b *Bridge) importTools(ctx context.Context) error {
	res, err := b.session.ListTools(ctx, nil)
	if err != nil {
		return fmt.Errorf("mcpclient: list tools from %s: %w", b.name, err)
	}
	for _, t := range res.Tools {
		upstream := t.Name
		qualified := b.name + toolSeparator + upstream
		schema, err := json.Marshal(t.InputSchema)
		if err != nil {
			return fmt.Errorf("mcpclient: schema of %s/%s: %w", b.name, upstream, err)
		}
		desc := t.Description
		if desc == "" {
			desc = "Upstream MCP tool " + upstream + " from " + b.name
		}
		err = b.registry.Register(capability.Tool{
			Name:        qualified,
			Description: desc,
			InputSchema: schema,
			Source:      capability.SourceMCP,
		}, b.handlerFor(upstream))
		if err != nil {
			if errors.Is(err, capability.ErrDuplicateTool) {
				// A second bridge for the same server name is a
				// configuration error worth surfacing, not a silent
				// partial import.
				return fmt.Errorf("mcpclient: %s already registered; two servers share the name %q", qualified, b.name)
			}
			return err
		}
		b.tools = append(b.tools, qualified)
	}
	return nil
}

// handlerFor forwards one tool call upstream and maps the result back.
func (b *Bridge) handlerFor(upstream string) capability.Handler {
	return func(ctx context.Context, args json.RawMessage) (*capability.Result, error) {
		params := &sdkmcp.CallToolParams{Name: upstream}
		if len(args) > 0 {
			// Arguments are passed through untouched: the upstream schema
			// is the contract, and re-encoding through map[string]any
			// would lose number precision and ordering.
			params.Arguments = args
		}
		res, err := b.session.CallTool(ctx, params)
		if err != nil {
			return nil, fmt.Errorf("mcpclient: call %s/%s: %w", b.name, upstream, err)
		}
		return fromSDKResult(res), nil
	}
}

// Tools returns the fully qualified names this bridge registered.
func (b *Bridge) Tools() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.tools))
	copy(out, b.tools)
	return out
}

// Close revokes this server's tools and drops the connection.
func (b *Bridge) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	names := make([]string, len(b.tools))
	copy(names, b.tools)
	b.mu.Unlock()

	for _, n := range names {
		b.registry.Unregister(n)
	}
	return b.session.Close()
}

// fromSDKResult maps MCP content onto the capability result shape.
func fromSDKResult(res *sdkmcp.CallToolResult) *capability.Result {
	out := &capability.Result{IsError: res.IsError}
	for _, c := range res.Content {
		switch v := c.(type) {
		case *sdkmcp.TextContent:
			out.Content = append(out.Content, capability.Content{Type: "text", Text: v.Text})
		case *sdkmcp.ImageContent:
			out.Content = append(out.Content, capability.Content{
				Type: "image", MIMEType: v.MIMEType, Data: v.Data,
			})
		default:
			// Unrepresentable content is summarized rather than dropped
			// silently: the model should know something came back.
			out.Content = append(out.Content, capability.Content{
				Type: "text", Text: fmt.Sprintf("[%T]", c),
			})
		}
	}
	if len(out.Content) == 0 {
		out.Content = append(out.Content, capability.Content{Type: "text", Text: ""})
	}
	return out
}

func transportFor(cfg ServerConfig) (sdkmcp.Transport, error) {
	switch cfg.Transport {
	case TransportStdio:
		// #nosec G204 -- the command comes from operator configuration, which
		// is exactly as trusted as lipstick's own config file.
		cmd := exec.Command(cfg.Command[0], cfg.Command[1:]...)
		// The SDK starts this command itself, so supervision has to be applied
		// here: group membership for a later group kill, and (on Linux) death
		// with lipstick. A server that survives us keeps its credentials.
		process.Prepare(cmd)
		cmd.Dir = cfg.WorkDir
		if cfg.Env != nil {
			cmd.Env = os.Environ()
			for k, v := range cfg.Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
		}
		return &sdkmcp.CommandTransport{Command: cmd}, nil
	case TransportHTTP:
		tr := &sdkmcp.StreamableClientTransport{Endpoint: cfg.Endpoint}
		if cfg.HeadersFunc != nil {
			tr.HTTPClient = &http.Client{Transport: headerRoundTripper{resolve: cfg.HeadersFunc}}
		} else if len(cfg.Headers) > 0 {
			headers := make(map[string]string, len(cfg.Headers))
			for k, v := range cfg.Headers {
				headers[k] = v
			}
			tr.HTTPClient = &http.Client{Transport: headerRoundTripper{resolve: fixedHeaders(headers)}}
		}
		return tr, nil
	default:
		return nil, fmt.Errorf("mcpclient: unknown transport %q", cfg.Transport)
	}
}

// headerRoundTripper applies headers to every request of a streamable HTTP
// connection. The transport runs per request, not per handshake, which is what
// makes a rotated token take effect without reconnecting.
type headerRoundTripper struct {
	resolve func(ctx context.Context) (map[string]string, error)
}

func (r headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	headers, err := r.resolve(req.Context())
	if err != nil {
		// The request is not sent. The caller (a tool call) sees this, which is
		// the difference between "the agent knows the sign-in lapsed" and a
		// 401 it cannot explain.
		return nil, err
	}
	clone := req.Clone(req.Context())
	for k, v := range headers {
		clone.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(clone)
}

func fixedHeaders(headers map[string]string) func(context.Context) (map[string]string, error) {
	return func(context.Context) (map[string]string, error) { return headers, nil }
}
