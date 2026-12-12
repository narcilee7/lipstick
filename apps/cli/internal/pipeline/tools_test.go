package pipeline

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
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
	plane, err := startToolPlane(ctx, workspace, socket, "test")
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
	plane, err := startToolPlane(context.Background(), workspace, socket, "test")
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
