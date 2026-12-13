package compose

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/browser"
	"github.com/lipstick-dev/lipstick/redact"
)

func tempSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "lip")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "run.sock")
}

// The plane is the only place where the environment, the catalog and the MCP
// ingress meet. If this test passes, a harness that speaks MCP can write a file
// through lipstick's filesystem environment.
func TestToolPlaneServesWorkspaceTools(t *testing.T) {
	workspace := t.TempDir()
	socket := tempSocket(t)

	ctx := context.Background()
	plane, err := startToolPlane(ctx, agent.Definition{}, workspace, socket, "test", nil, redact.New(), planeTransport{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plane.Close(context.Background()) }()

	if len(plane.Names()) == 0 {
		t.Fatal("no tools were bound")
	}

	dialCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatalf("dial ingress: %v", err)
	}
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "harness", Version: "test"}, nil)
	session, err := client.Connect(dialCtx, &sdkmcp.IOTransport{Reader: conn, Writer: conn}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = session.Close() }()

	list, err := session.ListTools(dialCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var writeTool bool
	for _, tool := range list.Tools {
		if tool.Name == "ws__fs_write" {
			writeTool = true
		}
	}
	if !writeTool {
		t.Fatalf("workspace tools not advertised: %+v", list.Tools)
	}

	res, err := session.CallTool(dialCtx, &sdkmcp.CallToolParams{
		Name:      "ws__fs_write",
		Arguments: map[string]any{"path": "notes/today.md", "content": "written over MCP"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("tool failed: %+v", res.Content)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "notes", "today.md"))
	if err != nil {
		t.Fatalf("tool did not touch the workspace: %v", err)
	}
	if strings.TrimSpace(string(data)) != "written over MCP" {
		t.Fatalf("content = %q", data)
	}
}

// Closing the plane must revoke the tools before the world behind them goes
// away: a registry that still advertises a closed environment is a dangling
// capability.
func TestToolPlaneCloseRemovesSocket(t *testing.T) {
	workspace := t.TempDir()
	socket := tempSocket(t)
	plane, err := startToolPlane(context.Background(), agent.Definition{}, workspace, socket, "test", nil, redact.New(), planeTransport{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(socket); err != nil {
		t.Fatalf("socket was not bound: %v", err)
	}
	if err := plane.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Fatalf("socket left behind: %v", err)
	}
}

// Declared environments are opened and their tools join the same registry as
// the workspace. The browser is the real driver (chromedp), skipped when no
// Chrome exists.
func TestToolPlaneBindsDeclaredBrowser(t *testing.T) {
	if _, err := browser.DetectChrome(); err != nil {
		t.Skipf("no Chrome available: %v", err)
	}
	def := agent.Definition{Environments: []agent.Environment{{
		Kind: agent.EnvBrowser, Name: "web", Browser: &agent.BrowserEnvironment{},
	}}}
	workspace := t.TempDir()
	socket := tempSocket(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	plane, err := startToolPlane(ctx, def, workspace, socket, "test", nil, redact.New(), planeTransport{}, nil)
	if err != nil {
		t.Skipf("browser unavailable: %v", err)
	}
	defer func() { _ = plane.Close(context.Background()) }()

	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "harness", Version: "test"}, nil)
	session, err := client.Connect(ctx, &sdkmcp.IOTransport{Reader: conn, Writer: conn}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()

	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var sawBrowser, sawWorkspace bool
	for _, tool := range list.Tools {
		switch tool.Name {
		case "web__browser_navigate":
			sawBrowser = true
		case "ws__fs_write":
			sawWorkspace = true
		}
	}
	if !sawBrowser || !sawWorkspace {
		t.Fatalf("tools = %+v (browser=%v workspace=%v)", list.Tools, sawBrowser, sawWorkspace)
	}
}

// Computer use is composed: the preset launches Playwright MCP, not a
// lipstick-side screenshot/click implementation.
func TestComputerPresetLaunchesPlaywrightMCP(t *testing.T) {
	def := agent.Definition{Environments: []agent.Environment{{
		Kind: agent.EnvComputer, Name: "computer",
	}}}
	envs, err := buildEnvironments(def, nil, redact.New())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := envs[0].Open(context.Background(), environment.SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := sess.ToolSources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 || sources[0].Name != "computer" || sources[0].Transport != "stdio" {
		t.Fatalf("sources = %+v", sources)
	}
	cmd := strings.Join(sources[0].Command, " ")
	for _, want := range []string{"npx", "@playwright/mcp", "--headless", "--output-dir"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("computer command missing %q: %s", want, cmd)
		}
	}
}

// MCP environments pass their descriptor through unchanged; the tool plane does
// not need to know what the server does.
func TestMCPEnvironmentPassesSource(t *testing.T) {
	def := agent.Definition{Environments: []agent.Environment{{
		Kind: agent.EnvMCP, Name: "cloud",
		MCP: &agent.MCPEnvironment{
			Command: []string{"my-mcp-server", "--flag"},
			Env:     map[string]string{"TOKEN": "x"},
		},
	}}}
	envs, err := buildEnvironments(def, nil, redact.New())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := envs[0].Open(context.Background(), environment.SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := sess.ToolSources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if sources[0].Name != "cloud" || sources[0].Command[0] != "my-mcp-server" || sources[0].Env["TOKEN"] != "x" {
		t.Fatalf("source = %+v", sources[0])
	}
}

func TestDuplicateToolPrefixIsRejected(t *testing.T) {
	def := agent.Definition{Environments: []agent.Environment{{
		Kind: agent.EnvBrowser, Name: "ws", Browser: &agent.BrowserEnvironment{},
	}}}
	if _, err := startToolPlane(context.Background(), def, t.TempDir(), tempSocket(t), "test", nil, redact.New(), planeTransport{}, nil); err == nil {
		t.Fatal("an environment colliding with the workspace prefix was accepted")
	}
}
