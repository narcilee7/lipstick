package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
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
