package mcpclient_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/capability/mcpclient"
)

// upstream is a fake external MCP server with two tools, served in-process.
func upstream(t *testing.T) sdkmcp.Transport {
	t.Helper()
	srv := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "upstream", Version: "0"}, nil)

	type echoArgs struct {
		Msg string `json:"msg"`
	}
	sdkmcp.AddTool(srv, &sdkmcp.Tool{Name: "echo", Description: "echo back"}, func(_ context.Context, _ *sdkmcp.CallToolRequest, args echoArgs) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{
			&sdkmcp.TextContent{Text: "upstream: " + args.Msg},
		}}, nil, nil
	})
	sdkmcp.AddTool(srv, &sdkmcp.Tool{Name: "fail", Description: "always errors"}, func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{
			IsError: true,
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "upstream refused"}},
		}, nil, nil
	})

	serverTransport, clientTransport := sdkmcp.NewInMemoryTransports()
	go func() { _ = srv.Run(context.Background(), serverTransport) }()
	return clientTransport
}

func connect(t *testing.T, reg *capability.Registry, name string) *mcpclient.Bridge {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	b, err := mcpclient.ConnectTransport(ctx, reg, name, upstream(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func TestImportQualifiesToolNames(t *testing.T) {
	reg := capability.NewRegistry()
	b := connect(t, reg, "github")

	names := b.Tools()
	if len(names) != 2 {
		t.Fatalf("imported %d tools, want 2", len(names))
	}
	for _, n := range names {
		if !strings.HasPrefix(n, "github__") {
			t.Fatalf("tool %q is not namespaced", n)
		}
	}
	got, ok := reg.Get("github__echo")
	if !ok {
		t.Fatalf("qualified tool missing; have %v", names)
	}
	if got.Source != capability.SourceMCP {
		t.Fatalf("source = %q, want mcp (so it can be revoked as a group)", got.Source)
	}
	if len(got.InputSchema) == 0 {
		t.Fatal("input schema was not passed through")
	}
	// The upstream schema must survive import unchanged.
	if !strings.Contains(string(got.InputSchema), `"msg"`) {
		t.Fatalf("schema = %s", got.InputSchema)
	}
}

func TestCallForwardsUpstream(t *testing.T) {
	reg := capability.NewRegistry()
	connect(t, reg, "github")

	res, err := reg.Call(context.Background(), "github__echo", json.RawMessage(`{"msg":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("unexpected error result: %+v", res.Content)
	}
	if res.Content[0].Text != "upstream: hi" {
		t.Fatalf("text = %q", res.Content[0].Text)
	}
}

// An upstream tool error is a result, not a transport failure: the model has to
// see "upstream refused" to react to it.
func TestUpstreamErrorIsAResult(t *testing.T) {
	reg := capability.NewRegistry()
	connect(t, reg, "github")

	res, err := reg.Call(context.Background(), "github__fail", nil)
	if err != nil {
		t.Fatalf("error escalated to transport failure: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected an in-band error result")
	}
	if res.Content[0].Text != "upstream refused" {
		t.Fatalf("text = %q", res.Content[0].Text)
	}
}

func TestCloseRevokesTools(t *testing.T) {
	reg := capability.NewRegistry()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, err := mcpclient.ConnectTransport(ctx, reg, "github", upstream(t))
	if err != nil {
		t.Fatal(err)
	}
	if reg.Len() == 0 {
		t.Fatal("no tools imported")
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if reg.Len() != 0 {
		t.Fatalf("registry still has %d tools after close", reg.Len())
	}
	// Idempotent: unload paths run more than once.
	if err := b.Close(); err != nil {
		t.Fatalf("second close = %v", err)
	}
}

// Two servers with the same name would make qualified names ambiguous; the
// second import must fail loudly rather than half-register.
func TestDuplicateServerNameRejected(t *testing.T) {
	reg := capability.NewRegistry()
	connect(t, reg, "github")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := mcpclient.ConnectTransport(ctx, reg, "github", upstream(t))
	if err == nil {
		t.Fatal("second bridge with the same name was accepted")
	}
	if !strings.Contains(err.Error(), "already registered") {
		t.Fatalf("error = %v", err)
	}
}

func TestConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		cfg  mcpclient.ServerConfig
		ok   bool
	}{
		{"stdio needs command", mcpclient.ServerConfig{Name: "x", Transport: mcpclient.TransportStdio}, false},
		{"http needs endpoint", mcpclient.ServerConfig{Name: "x", Transport: mcpclient.TransportHTTP}, false},
		{"transport required", mcpclient.ServerConfig{Name: "x"}, false},
		{"unknown transport", mcpclient.ServerConfig{Name: "x", Transport: "carrier-pigeon"}, false},
		{"separator in name", mcpclient.ServerConfig{Name: "a__b", Transport: mcpclient.TransportStdio, Command: []string{"x"}}, false},
		{"valid stdio", mcpclient.ServerConfig{Name: "github", Transport: mcpclient.TransportStdio, Command: []string{"npx", "server"}}, true},
		{"valid http", mcpclient.ServerConfig{Name: "github", Transport: mcpclient.TransportHTTP, Endpoint: "http://localhost:9000"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.ok && err != nil {
				t.Fatalf("rejected valid config: %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("accepted invalid config")
			}
		})
	}
}

func TestConnectRequiresRegistry(t *testing.T) {
	_, err := mcpclient.Connect(context.Background(), nil, mcpclient.ServerConfig{})
	if err == nil {
		t.Fatal("nil registry accepted")
	}
	if !strings.Contains(err.Error(), "registry") {
		t.Fatalf("error = %v", err)
	}
}
