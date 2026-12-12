package mcpclient

// The claim under test is the one the user feels: a session that outlives its
// access token keeps working. This uses the real SDK on both sides — a real
// streamable-HTTP MCP server, a real client — so the per-request header
// resolution is proven where it actually has to hold, not only in the transport
// in isolation.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lipstick-dev/lipstick/capability"
)

func TestConnectionKeepsWorkingWhenTheTokenRotates(t *testing.T) {
	// The server accepts exactly one bearer token at a time; rotating it stands
	// in for "the access token expired and the credential store refreshed".
	var mu sync.Mutex
	current := "tok-1"

	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "fake", Version: "0"}, nil)
	sdkmcp.AddTool(server, &sdkmcp.Tool{Name: "ping", Description: "pong"},
		func(ctx context.Context, _ *sdkmcp.CallToolRequest, _ struct{}) (*sdkmcp.CallToolResult, struct{}, error) {
			return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "pong"}}}, struct{}{}, nil
		})
	mcpHandler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server }, nil)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		want := "Bearer " + current
		mu.Unlock()
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	ctx := context.Background()
	reg := capability.NewRegistry()
	bridge, err := Connect(ctx, reg, ServerConfig{
		Name:      "live",
		Transport: TransportHTTP,
		Endpoint:  srv.URL,
		// Resolved per request, so it always returns whatever is valid now.
		HeadersFunc: func(context.Context) (map[string]string, error) {
			mu.Lock()
			defer mu.Unlock()
			return map[string]string{"Authorization": "Bearer " + current}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()

	if got := bridge.Tools(); len(got) != 1 || got[0] != "live__ping" {
		t.Fatalf("tools = %v", got)
	}
	call := func() error {
		_, err := reg.Call(ctx, "live__ping", nil)
		return err
	}
	if err := call(); err != nil {
		t.Fatalf("call with the first token: %v", err)
	}

	// The token the session started with is now dead. Nothing reconnects.
	mu.Lock()
	current = "tok-2"
	mu.Unlock()

	if err := call(); err != nil {
		t.Fatalf("call after rotation: %v (the connection captured its token at connect time)", err)
	}
}

// The negative half: a fixed header map keeps using the dead token, which is why
// an OAuth connector must not be configured that way. The test documents the
// difference rather than trusting the comment.
func TestFixedHeadersDoNotRenew(t *testing.T) {
	var mu sync.Mutex
	current := "tok-1"
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "fake", Version: "0"}, nil)
	sdkmcp.AddTool(server, &sdkmcp.Tool{Name: "ping"}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, _ struct{}) (*sdkmcp.CallToolResult, struct{}, error) {
		return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "pong"}}}, struct{}{}, nil
	})
	mcpHandler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		want := "Bearer " + current
		mu.Unlock()
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	ctx := context.Background()
	reg := capability.NewRegistry()
	bridge, err := Connect(ctx, reg, ServerConfig{
		Name:      "frozen",
		Transport: TransportHTTP,
		Endpoint:  srv.URL,
		Headers:   map[string]string{"Authorization": "Bearer tok-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()

	mu.Lock()
	current = "tok-2"
	mu.Unlock()
	if _, err := reg.Call(ctx, "frozen__ping", nil); err == nil {
		t.Fatal("a fixed header kept working after rotation; the test is not exercising the difference")
	}
}

// A resolver failure surfaces as a tool-call error that names the fix, and the
// request never leaves the machine.
func TestFailedResolutionFailsTheCall(t *testing.T) {
	var hits int
	var mu sync.Mutex
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "fake", Version: "0"}, nil)
	sdkmcp.AddTool(server, &sdkmcp.Tool{Name: "ping"}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, _ struct{}) (*sdkmcp.CallToolResult, struct{}, error) {
		mu.Lock()
		hits++
		mu.Unlock()
		return &sdkmcp.CallToolResult{}, struct{}{}, nil
	})
	mcpHandler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server }, nil)
	srv := httptest.NewServer(mcpHandler)
	defer srv.Close()

	revoked := false
	ctx := context.Background()
	reg := capability.NewRegistry()
	bridge, err := Connect(ctx, reg, ServerConfig{
		Name:      "gone",
		Transport: TransportHTTP,
		Endpoint:  srv.URL,
		HeadersFunc: func(context.Context) (map[string]string, error) {
			if revoked {
				return nil, fmt.Errorf("connector gone: credential: not found — run `lipstick connectors login gone`")
			}
			return map[string]string{"Authorization": "Bearer tok"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()

	revoked = true
	mu.Lock()
	before := hits
	mu.Unlock()
	_, err = reg.Call(ctx, "gone__ping", nil)
	if err == nil {
		t.Fatal("call succeeded with an unresolvable credential")
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != before {
		t.Fatal("the request reached the server despite the resolver failing")
	}
}
