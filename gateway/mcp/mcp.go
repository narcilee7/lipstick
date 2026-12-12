// Package mcp is the gateway's MCP ingress: it exposes the capability registry
// to harnesses over the Model Context Protocol, which is how a harness asks
// lipstick for tools instead of bringing its own.
//
// Protocol framing, initialization, capability negotiation and JSON-schema
// advertisement all come from github.com/modelcontextprotocol/go-sdk. This
// package only decides transport lifecycle and how a registry tool maps onto an
// MCP tool call.
//
// Transports:
//
//   - stdio: the harness is configured to spawn `lipstick mcp-bridge` (or the
//     daemon hands it a socket path), which is the shape every harness already
//     understands.
//   - Unix socket: lipstick listens, the harness connects back. This survives
//     multiple harness processes sharing one daemon.
package mcp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lipstick-dev/lipstick/capability"
)

// Identity is how the ingress announces itself to a harness.
type Identity struct {
	Name    string
	Title   string
	Version string
}

// Server serves the capability registry over MCP.
type Server struct {
	registry *capability.Registry
	identity Identity
}

// New builds an ingress over a registry.
func New(reg *capability.Registry, id Identity) (*Server, error) {
	if reg == nil {
		return nil, errors.New("mcp: registry is required")
	}
	if id.Name == "" {
		id.Name = "lipstick"
	}
	if id.Version == "" {
		id.Version = "dev"
	}
	return &Server{registry: reg, identity: id}, nil
}

// SDKServer builds the MCP server with the current registry snapshot bound.
//
// Tools are registered eagerly: a harness enumerates tools at session start, so
// the set must be stable for the life of a session. Changes during a session
// are announced through tools/list_changed only if a caller re-builds the
// server; today the supervisor rebuilds on definition change.
func (s *Server) SDKServer() *sdkmcp.Server {
	srv := sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    s.identity.Name,
		Title:   s.identity.Title,
		Version: s.identity.Version,
	}, nil)

	for _, tool := range s.registry.List() {
		srv.AddTool(toBeSDKTool(tool), s.handlerFor(tool.Name))
	}
	return srv
}

// handlerFor adapts one registry tool to an MCP tool handler.
func (s *Server) handlerFor(name string) sdkmcp.ToolHandler {
	return func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		res, err := s.registry.Call(ctx, name, argumentsOf(req))
		if err != nil {
			// An unknown tool or a handler failure is reported in-band: the
			// model must see the failure to recover from it, and an MCP
			// protocol error would abort the whole call instead.
			return toSDKResult(capability.Errorf("%v", err)), nil
		}
		return toSDKResult(res), nil
	}
}

// RunStdio serves MCP over stdin/stdout until ctx is canceled. This is the
// transport used when lipstick acts as a stdio MCP server for a harness.
func (s *Server) RunStdio(ctx context.Context) error {
	return s.SDKServer().Run(ctx, &sdkmcp.StdioTransport{})
}

// Listen creates the Unix socket the ingress serves on.
//
// It is split from Serve so a caller can know the socket is bound before it
// spawns the harness that will connect to it: a harness that races the bind
// reports "MCP server unavailable" and the tools silently never exist.
func Listen(socketPath string) (net.Listener, error) {
	if socketPath == "" {
		return nil, errors.New("mcp: socket path is required")
	}
	// Unix socket paths are capped (104 bytes on macOS, 108 on Linux). A deep
	// state directory otherwise fails with the unhelpful "invalid argument".
	if len(socketPath) > 100 {
		return nil, fmt.Errorf("mcp: socket path is %d bytes, too long for a Unix socket (max 100): %s", len(socketPath), socketPath)
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return nil, fmt.Errorf("mcp: create socket dir: %w", err)
	}
	// A stale socket from a killed process would block the bind.
	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("mcp: remove stale socket: %w", err)
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("mcp: listen: %w", err)
	}
	// The socket is owner-only: only the account running lipstick may hand
	// its tools to a harness.
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("mcp: chmod socket: %w", err)
	}
	return ln, nil
}

// Serve listens on a Unix socket and serves MCP to each connection.
//
// A Unix socket rather than a port: the ingress is local-only by design, file
// permissions carry the access control, and there is no port to collide with or
// expose.
func (s *Server) Serve(ctx context.Context, socketPath string) error {
	ln, err := Listen(socketPath)
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	return s.ServeListener(ctx, ln)
}

// ListenTCP binds a loopback HTTP ingress. It exists for remote harness
// placement: the engine cannot reach a local Unix socket, but an ssh reverse
// tunnel can carry a loopback TCP port to it.
func ListenTCP(addr string) (net.Listener, error) {
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	return net.Listen("tcp", addr)
}

// ServeHTTP exposes the registry over MCP Streamable HTTP. The token, when set,
// is required as a Bearer credential: a tunnel makes the port reachable from
// another host, so file permissions are no longer the access control.
func (s *Server) ServeHTTP(ctx context.Context, ln net.Listener, token string) error {
	handler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server {
		return s.SDKServer()
	}, &sdkmcp.StreamableHTTPOptions{Stateless: true})

	srv := &http.Server{
		Handler:           bearerGuard(handler, token),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func bearerGuard(next http.Handler, token string) http.Handler {
	if token == "" {
		return next
	}
	want := "Bearer " + token
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(want)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Bridge connects a harness's stdio to an ingress socket, passing MCP framing
// through unchanged.
//
// Every harness understands stdio MCP; almost none understand a Unix socket.
// Bridging in a child process (`lipstick mcp --stdio --upstream <socket>`) is
// what lets one live registry serve several engines without each of them
// needing a socket transport. No protocol code lives here on purpose: the bytes
// are already MCP.
func Bridge(ctx context.Context, socketPath string, in io.Reader, out io.Writer) error {
	if socketPath == "" {
		return errors.New("mcp: upstream socket path is required")
	}
	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		return fmt.Errorf("mcp: dial upstream %s: %w", socketPath, err)
	}
	defer func() { _ = conn.Close() }()

	// stdin -> socket. When stdin closes the harness is done sending, but the
	// server may still have a final response in flight: half-close and let the
	// other direction drain instead of tearing the connection down.
	go func() {
		_, _ = io.Copy(conn, in)
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()

	outDone := make(chan error, 1)
	go func() {
		_, err := io.Copy(out, conn)
		outDone <- err
	}()

	// Ending on the first direction to finish would drop the response to the
	// harness's last request (the flake we just fixed in runwatch, one layer
	// down), so wait for the server side to close.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-outDone:
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("mcp: bridge: %w", err)
		}
		return nil
	}
}

// ServeListener serves MCP on any listener, one SDK server per accepted
// connection. Tests use it with an in-process listener.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return ctx.Err()
			}
			return fmt.Errorf("mcp: accept: %w", err)
		}
		go func(conn net.Conn) {
			defer func() { _ = conn.Close() }()
			// Each connection gets its own MCP server: sessions are
			// independent, and one harness disconnecting must not affect
			// another. A dropped connection is normal (harness exit), so
			// the error is not propagated to the accept loop.
			srv := s.SDKServer()
			_ = srv.Run(ctx, &sdkmcp.IOTransport{Reader: conn, Writer: conn})
		}(conn)
	}
}

// toBeSDKTool maps a registry tool onto the MCP tool shape.
func toBeSDKTool(t capability.Tool) *sdkmcp.Tool {
	schema := t.InputSchema
	if len(schema) == 0 {
		// MCP requires an object schema; a tool that takes nothing still
		// needs one.
		schema = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return &sdkmcp.Tool{
		Name:        t.Name,
		Description: t.Description,
		InputSchema: schema,
	}
}

func toSDKResult(r *capability.Result) *sdkmcp.CallToolResult {
	out := &sdkmcp.CallToolResult{IsError: r.IsError}
	for _, c := range r.Content {
		switch c.Type {
		case "image":
			out.Content = append(out.Content, &sdkmcp.ImageContent{
				Data:     c.Data,
				MIMEType: c.MIMEType,
			})
		default:
			out.Content = append(out.Content, &sdkmcp.TextContent{Text: c.Text})
		}
	}
	return out
}

func argumentsOf(req *sdkmcp.CallToolRequest) json.RawMessage {
	if req == nil || req.Params == nil {
		return nil
	}
	return req.Params.Arguments
}

// Transport names accepted by ParseTransport, for CLI wiring.
const (
	TransportStdio  = "stdio"
	TransportSocket = "socket"
)

// ParseTransport validates a transport name.
func ParseTransport(s string) (string, error) {
	switch s {
	case TransportStdio, TransportSocket, "":
		return s, nil
	default:
		return "", fmt.Errorf("mcp: unknown transport %q (want %q or %q)", s, TransportStdio, TransportSocket)
	}
}

// DefaultSocketPath is where the daemon's ingress socket lives.
func DefaultSocketPath(stateDir string) string {
	if stateDir == "" {
		stateDir = "."
	}
	return filepath.Join(stateDir, "mcp.sock")
}

// dialTimeout bounds the readiness check used by `lipstick doctor`-style
// probes; it is exported as a var so tests can shorten it.
var dialTimeout = 2 * time.Second

// Reachable reports whether an ingress socket answers.
func Reachable(socketPath string) bool {
	conn, err := net.DialTimeout("unix", socketPath, dialTimeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
