package local_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/gateway/acp"
	"github.com/lipstick-dev/lipstick/gateway/acp/local"
)

var errRefused = errors.New("refused by policy")

func testFS(t *testing.T) (*local.FS, string) {
	t.Helper()
	root := t.TempDir()
	// Resolve the root the way the service does (macOS /var -> /private/var).
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := local.NewFS(real)
	if err != nil {
		t.Fatal(err)
	}
	return fs, real
}

func TestReadWriteInsideRoot(t *testing.T) {
	fs, root := testFS(t)
	ctx := context.Background()

	if err := fs.WriteTextFile(ctx, acp.WriteFileRequest{Path: filepath.Join(root, "a.txt"), Content: "one\ntwo\nthree"}); err != nil {
		t.Fatal(err)
	}
	got, err := fs.ReadTextFile(ctx, acp.ReadFileRequest{Path: filepath.Join(root, "a.txt")})
	if err != nil {
		t.Fatal(err)
	}
	if got != "one\ntwo\nthree" {
		t.Fatalf("content = %q", got)
	}
}

func TestReadRespectsLineAndLimit(t *testing.T) {
	fs, root := testFS(t)
	ctx := context.Background()
	path := filepath.Join(root, "a.txt")
	if err := fs.WriteTextFile(ctx, acp.WriteFileRequest{Path: path, Content: "l1\nl2\nl3\nl4"}); err != nil {
		t.Fatal(err)
	}
	line, limit := 2, 2
	got, err := fs.ReadTextFile(ctx, acp.ReadFileRequest{Path: path, Line: &line, Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	if got != "l2\nl3" {
		t.Fatalf("sliced content = %q", got)
	}
}

// The whole point of the package: an external agent asking for a file outside
// the session must be refused, lexically and through symlinks.
func TestOutsideRootIsRefused(t *testing.T) {
	fs, root := testFS(t)
	ctx := context.Background()

	cases := map[string]string{
		"parent traversal": filepath.Join(root, "..", "escape.txt"),
		"absolute outside": "/etc/passwd",
	}
	for name, p := range cases {
		if _, err := fs.ReadTextFile(ctx, acp.ReadFileRequest{Path: p}); err == nil {
			t.Fatalf("%s: read allowed", name)
		}
		if err := fs.WriteTextFile(ctx, acp.WriteFileRequest{Path: p, Content: "x"}); err == nil {
			t.Fatalf("%s: write allowed", name)
		}
	}

	// A symlink inside the root pointing outside must not become a hole.
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := fs.ReadTextFile(ctx, acp.ReadFileRequest{Path: link}); err == nil {
		t.Fatal("symlink escape allowed")
	}
}

func TestTerminalsRunAndCapture(t *testing.T) {
	root := t.TempDir()
	terms, err := local.NewTerminals(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = terms.Close(context.Background()) }()

	id, err := terms.Create(context.Background(), acp.TerminalCreateRequest{Command: "echo", Args: []string{"hello"}})
	if err != nil {
		t.Fatal(err)
	}
	exit, err := terms.WaitForExit(context.Background(), "s1", id)
	if err != nil {
		t.Fatal(err)
	}
	if exit.ExitCode == nil || *exit.ExitCode != 0 {
		t.Fatalf("exit = %+v", exit)
	}
	out, err := terms.Output(context.Background(), "s1", id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Output, "hello") {
		t.Fatalf("output = %q", out.Output)
	}
	if out.ExitStatus == nil || *out.ExitStatus.ExitCode != 0 {
		t.Fatalf("output exit = %+v", out.ExitStatus)
	}
}

func TestTerminalCwdIsConfined(t *testing.T) {
	terms, err := local.NewTerminals(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = terms.Close(context.Background()) }()

	if _, err := terms.Create(context.Background(), acp.TerminalCreateRequest{
		Command: "pwd", Cwd: "/etc",
	}); err == nil {
		t.Fatal("command allowed to run in /etc")
	}
}

func TestTerminalKillStopsProcess(t *testing.T) {
	root := t.TempDir()
	terms, err := local.NewTerminals(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = terms.Close(context.Background()) }()

	id, err := terms.Create(context.Background(), acp.TerminalCreateRequest{Command: "sleep", Args: []string{"30"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := terms.Kill(context.Background(), "s1", id); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	exit, err := terms.WaitForExit(ctx, "s1", id)
	if err != nil {
		t.Fatalf("wait after kill: %v", err)
	}
	if exit.ExitCode != nil && *exit.ExitCode == 0 && exit.Signal == "" {
		t.Fatalf("process looks cleanly exited: %+v", exit)
	}
}

func TestNonZeroExitIsReported(t *testing.T) {
	terms, err := local.NewTerminals(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = terms.Close(context.Background()) }()

	id, err := terms.Create(context.Background(), acp.TerminalCreateRequest{Command: "sh", Args: []string{"-c", "exit 3"}})
	if err != nil {
		t.Fatal(err)
	}
	exit, err := terms.WaitForExit(context.Background(), "s1", id)
	if err != nil {
		t.Fatal(err)
	}
	if exit.ExitCode == nil || *exit.ExitCode != 3 {
		t.Fatalf("exit = %+v", exit)
	}
}

// The wrapper is where lipstick's sandbox enters; a refusal must prevent the
// command from running at all.
func TestWrapperCanRefuse(t *testing.T) {
	terms, err := local.NewTerminals(t.TempDir(), func(_ *exec.Cmd) (func() error, error) {
		return nil, errRefused
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := terms.Create(context.Background(), acp.TerminalCreateRequest{Command: "echo"}); err == nil {
		t.Fatal("wrapper refusal ignored")
	}
}

func TestOutputIsBounded(t *testing.T) {
	terms, err := local.NewTerminals(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	terms.OutputLimit = 16
	defer func() { _ = terms.Close(context.Background()) }()

	id, err := terms.Create(context.Background(), acp.TerminalCreateRequest{
		Command: "sh", Args: []string{"-c", "printf '0123456789abcdefghijklmnop'"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := terms.WaitForExit(context.Background(), "s1", id); err != nil {
		t.Fatal(err)
	}
	out, err := terms.Output(context.Background(), "s1", id)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Output) > 16 || !out.Truncated {
		t.Fatalf("output len=%d truncated=%v", len(out.Output), out.Truncated)
	}
}

func TestUnknownTerminalIsAnError(t *testing.T) {
	terms, err := local.NewTerminals(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := terms.Output(context.Background(), "s1", "nope"); err == nil {
		t.Fatal("unknown terminal accepted")
	}
}
