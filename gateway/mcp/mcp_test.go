package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/gateway/mcp"
)

// registryWithTools builds a catalog with two tools: one echoing its args and
// one failing in-band.
func registryWithTools(t *testing.T) *capability.Registry {
	t.Helper()
	reg := capability.NewRegistry()

	echoSchema := json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}},"required":["msg"]}`)
	if err := reg.Register(capability.Tool{
		Name:        "echo",
		Description: "echo the message back",
		InputSchema: echoSchema,
		Source:      capability.SourceHost,
	}, func(_ context.Context, args json.RawMessage) (*capability.Result, error) {
		var in struct {
			Msg string `json:"msg"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, err
		}
		return capability.Text("echo: " + in.Msg), nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := reg.Register(capability.Tool{
		Name:        "boom",
		Description: "always fails",
		Source:      capability.SourceHost,
	}, func(context.Context, json.RawMessage) (*capability.Result, error) {
		return nil, errors.New("disk is on fire")
	}); err != nil {
		t.Fatal(err)
	}
	return reg
}

// connectPair wires a real SDK client to the ingress over in-memory transports,
// so list/call go through actual MCP JSON-RPC framing.
func connectPair(t *testing.T, reg *capability.Registry) (context.Context, *sdkmcp.ClientSession) {
	t.Helper()
	srv, err := mcp.New(reg, mcp.Identity{Name: "lipstick", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	serverTransport, clientTransport := sdkmcp.NewInMemoryTransports()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	serverDone := make(chan error, 1)
	go func() { serverDone <- srv.SDKServer().Run(ctx, serverTransport) }()

	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "harness", Version: "test"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		<-serverDone
	})
	return ctx, session
}

func TestListToolsAdvertisesRegistrySchema(t *testing.T) {
	reg := registryWithTools(t)
	ctx, session := connectPair(t, reg)

	res, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(res.Tools))
	}
	// Stable ordering: a harness diffing tool lists must not see churn.
	if res.Tools[0].Name != "boom" || res.Tools[1].Name != "echo" {
		t.Fatalf("tool order = %q, %q", res.Tools[0].Name, res.Tools[1].Name)
	}
	echo := res.Tools[1]
	if echo.Description != "echo the message back" {
		t.Fatalf("description = %q", echo.Description)
	}
	schema, err := json.Marshal(echo.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(schema), `"required":["msg"]`) {
		t.Fatalf("input schema was rewritten: %s", schema)
	}
}

func TestCallToolRoundTrip(t *testing.T) {
	reg := registryWithTools(t)
	ctx, session := connectPair(t, reg)

	res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "echo",
		Arguments: map[string]any{"msg": "hello"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("result is an error: %+v", res.Content)
	}
	if len(res.Content) != 1 {
		t.Fatalf("content = %d", len(res.Content))
	}
	text, ok := res.Content[0].(*sdkmcp.TextContent)
	if !ok || text.Text != "echo: hello" {
		t.Fatalf("content = %#v", res.Content[0])
	}
}

// A handler failure must reach the model as an error result, not as a protocol
// error: an aborted call teaches the model nothing and aborts the turn.
func TestHandlerErrorIsReportedInBand(t *testing.T) {
	reg := registryWithTools(t)
	ctx, session := connectPair(t, reg)

	res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "boom"})
	if err != nil {
		t.Fatalf("protocol error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected an in-band error result")
	}
	text, ok := res.Content[0].(*sdkmcp.TextContent)
	if !ok || !strings.Contains(text.Text, "disk is on fire") {
		t.Fatalf("error text = %#v", res.Content[0])
	}
}

// The SDK rejects tool names it never advertised, so the registry's own
// unknown-tool path is exercised by a tool that disappears mid-session — which
// is what happens when a definition unloads.
func TestToolRemovedMidSessionFailsInBand(t *testing.T) {
	reg := registryWithTools(t)
	ctx, session := connectPair(t, reg)

	reg.Unregister("echo")
	res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "echo",
		Arguments: map[string]any{"msg": "hi"},
	})
	if err != nil {
		t.Fatalf("protocol error: %v", err)
	}
	if !res.IsError {
		t.Fatal("removed tool should fail in-band")
	}
	text := res.Content[0].(*sdkmcp.TextContent)
	if !strings.Contains(text.Text, "unknown tool") {
		t.Fatalf("error text = %q", text.Text)
	}
}

// A tool registered without a schema must still advertise a valid object
// schema, or strict clients reject the whole tool list.
func TestToolWithoutSchemaGetsObjectSchema(t *testing.T) {
	reg := capability.NewRegistry()
	if err := reg.Register(capability.Tool{Name: "noargs"}, func(context.Context, json.RawMessage) (*capability.Result, error) {
		return capability.Text("ok"), nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, session := connectPair(t, reg)
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := json.Marshal(res.Tools[0].InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(schema), `"type":"object"`) {
		t.Fatalf("schema = %s", schema)
	}
}

// The Unix-socket transport is what lets several harness processes share one
// daemon's tool catalog without a public port.
func TestUnixSocketServesMultipleSessions(t *testing.T) {
	reg := registryWithTools(t)
	srv, err := mcp.New(reg, mcp.Identity{Name: "lipstick", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	sock := shortSocketPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(ctx, sock) }()

	// Wait for the listener to appear.
	deadline := time.Now().Add(5 * time.Second)
	for !mcp.Reachable(sock) {
		if time.Now().After(deadline) {
			t.Fatal("socket never became reachable")
		}
		time.Sleep(10 * time.Millisecond)
	}

	for i := 0; i < 2; i++ {
		conn, err := net.Dial("unix", sock)
		if err != nil {
			t.Fatalf("dial %d: %v", i, err)
		}
		transport := &sdkmcp.IOTransport{Reader: conn, Writer: conn}
		client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "harness"}, nil)
		session, err := client.Connect(ctx, transport, nil)
		if err != nil {
			t.Fatalf("connect %d: %v", i, err)
		}
		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "echo",
			Arguments: map[string]any{"msg": "hi"},
		})
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		text := res.Content[0].(*sdkmcp.TextContent)
		if text.Text != "echo: hi" {
			t.Fatalf("session %d text = %q", i, text.Text)
		}
		_ = session.Close()
	}

	cancel()
	select {
	case <-serveDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after cancel")
	}
}

func TestSocketPermissionsAreOwnerOnly(t *testing.T) {
	reg := capability.NewRegistry()
	srv, err := mcp.New(reg, mcp.Identity{})
	if err != nil {
		t.Fatal(err)
	}
	sock := shortSocketPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, sock) }()

	deadline := time.Now().Add(5 * time.Second)
	for !mcp.Reachable(sock) {
		if time.Now().After(deadline) {
			t.Fatal("socket never appeared")
		}
		time.Sleep(10 * time.Millisecond)
	}
	info, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("socket mode = %o, want 600", mode)
	}
}

// shortSocketPath returns a socket path under /tmp: macOS limits AF_UNIX paths
// to 104 bytes, and t.TempDir() paths are longer than that.
func shortSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "lips-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "mcp.sock")
}

func TestTransportParsing(t *testing.T) {
	for _, ok := range []string{"stdio", "socket", ""} {
		if _, err := mcp.ParseTransport(ok); err != nil {
			t.Fatalf("ParseTransport(%q) = %v", ok, err)
		}
	}
	if _, err := mcp.ParseTransport("carrier-pigeon"); err == nil {
		t.Fatal("unknown transport accepted")
	}
}

func TestNewRequiresRegistry(t *testing.T) {
	if _, err := mcp.New(nil, mcp.Identity{}); err == nil {
		t.Fatal("nil registry accepted")
	}
}

// The socket is the transport the run path actually uses: the harness leaves a
// bridge process behind and that process dials this listener.
// shortSocket returns a Unix socket path that fits the platform limit; a
// t.TempDir() path on macOS is already too long for bind(2).
func shortSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "lip")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(dir)
	})
	return filepath.Join(dir, "mcp.sock")
}

func TestSocketIngressServesLiveRegistry(t *testing.T) {
	reg := registryWithTools(t)
	srv, err := mcp.New(reg, mcp.Identity{Name: "lipstick", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	socket := shortSocket(t)
	ln, err := mcp.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = srv.ServeListener(ctx, ln) }()

	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "bridge", Version: "test"}, nil)
	session, err := client.Connect(ctx, &sdkmcp.IOTransport{Reader: conn, Writer: conn}, nil)
	if err != nil {
		t.Fatalf("connect over socket: %v", err)
	}
	defer func() { _ = session.Close() }()

	res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
		Name: "echo", Arguments: map[string]any{"msg": "via socket"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("call failed: %+v", res.Content)
	}
	if text, ok := res.Content[0].(*sdkmcp.TextContent); !ok || text.Text != "echo: via socket" {
		t.Fatalf("content = %#v", res.Content[0])
	}
	if !mcp.Reachable(socket) {
		t.Fatal("socket does not answer")
	}
}

// Bridge is byte plumbing, not MCP logic: verify the framing passes through
// and that EOF on stdin ends the bridge instead of hanging the harness.
func TestBridgePassesBytesBothWays(t *testing.T) {
	socket := shortSocket(t)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		buf := make([]byte, 4)
		if _, err := io.ReadFull(conn, buf); err != nil {
			return
		}
		_, _ = conn.Write([]byte("pong"))
	}()

	var out bytes.Buffer
	in := strings.NewReader("ping")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := mcp.Bridge(ctx, socket, in, &out); err != nil {
		t.Fatalf("bridge: %v", err)
	}
	<-serverDone
	if out.String() != "pong" {
		t.Fatalf("out = %q", out.String())
	}
}

func TestBridgeMissingUpstreamFailsLoudly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := mcp.Bridge(ctx, filepath.Join(t.TempDir(), "nope.sock"), strings.NewReader(""), io.Discard)
	if err == nil {
		t.Fatal("expected an error for a missing upstream")
	}
}

// Remote harness placement needs an HTTP ingress: the engine cannot dial a
// local Unix socket, but an ssh reverse tunnel can carry loopback TCP.
func TestHTTPIngressWithToken(t *testing.T) {
	reg := registryWithTools(t)
	srv, err := mcp.New(reg, mcp.Identity{Name: "lipstick", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := mcp.ListenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = srv.ServeHTTP(ctx, ln, "s3cret") }()

	url := "http://" + ln.Addr().String() + "/mcp"
	connect := func(token string) (*sdkmcp.ClientSession, error) {
		transport := &sdkmcp.StreamableClientTransport{
			Endpoint: url,
			HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if token != "" {
					r.Header.Set("Authorization", "Bearer "+token)
				}
				return http.DefaultTransport.RoundTrip(r)
			})},
		}
		client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "remote", Version: "test"}, nil)
		return client.Connect(ctx, transport, nil)
	}

	if _, err := connect(""); err == nil {
		t.Fatal("connected without a token")
	}
	session, err := connect("s3cret")
	if err != nil {
		t.Fatalf("connect with token: %v", err)
	}
	defer func() { _ = session.Close() }()
	res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "echo", Arguments: map[string]any{"msg": "over http"}})
	if err != nil {
		t.Fatal(err)
	}
	if text, ok := res.Content[0].(*sdkmcp.TextContent); !ok || text.Text != "echo: over http" {
		t.Fatalf("content = %#v", res.Content[0])
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
