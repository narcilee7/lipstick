// Package conformance holds the shared behavior suite every sandbox
// enforcement backend must pass. It proves isolation with real child
// processes rather than inspecting generated flags.
package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lipstick-dev/lipstick/sandbox"
)

// Factory builds a fresh backend for one subtest. Backends that cannot run on
// the current host should skip via t.Skip inside the factory.
type Factory func(t *testing.T) sandbox.Backend

// RunBackendSuite asserts the sandbox.Backend contract.
func RunBackendSuite(t *testing.T, factory Factory) {
	t.Helper()

	t.Run("info is well formed", func(t *testing.T) {
		b := factory(t)
		info := b.Info()
		if info.Name == "" || info.Enforcement == "" {
			t.Fatalf("incomplete backend info: %+v", info)
		}
	})

	t.Run("invalid policy is rejected", func(t *testing.T) {
		b := factory(t)
		_, err := b.Wrap(context.Background(), sandbox.Policy{
			Filesystem: "invalid",
			Network:    sandbox.NetworkOff,
		}, t.TempDir(), trueCommand())
		if !errors.Is(err, sandbox.ErrInvalidPolicy) {
			t.Fatalf("Wrap invalid policy = %v, want ErrInvalidPolicy", err)
		}
	})

	t.Run("wrapped command executes with args and env", func(t *testing.T) {
		b := factory(t)
		var stdout bytes.Buffer
		cmd := echoEnvCommand()
		cmd.Env = append(os.Environ(), "SB_TEST_VALUE=world")
		cmd.Stdout = &stdout
		runWrapped(t, b, sandbox.DefaultPolicy(), t.TempDir(), cmd)
		if strings.TrimSpace(stdout.String()) != "hello-world" {
			t.Fatalf("stdout = %q, want hello-world", stdout.String())
		}
	})

	t.Run("read-only denies workspace writes", func(t *testing.T) {
		requirePOSIXShell(t)
		b := factory(t)
		if !b.Info().Caps.ReadOnlyFS {
			t.Skip("backend does not enforce read-only filesystem")
		}
		// Use a workspace outside the system temp dir: backends commonly allow
		// scratch writes to $TMPDIR even under read-only policy.
		ws := outsideDir(t)
		err := tryRun(t, b, sandbox.DefaultPolicy(), ws, sandbox.Command{
			Path: "sh", Args: []string{"-c", "echo x > blocked.txt"},
		})
		if err == nil {
			t.Fatal("write inside read-only workspace succeeded")
		}
		assertAbsent(t, filepath.Join(ws, "blocked.txt"))
	})

	t.Run("workspace-write confines writes and protects git metadata", func(t *testing.T) {
		requirePOSIXShell(t)
		b := factory(t)
		if !b.Info().Caps.WorkspaceWrite {
			t.Skip("backend does not enforce workspace-write")
		}
		ws := t.TempDir()
		if err := os.MkdirAll(filepath.Join(ws, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		outside := outsideDir(t)
		// Enforcement is left empty: this suite is backend-neutral and each
		// backend applies its native mechanism.
		policy := sandbox.Policy{
			Filesystem: sandbox.FilesystemWorkspaceWrite,
			Network:    sandbox.NetworkOff,
		}

		runWrapped(t, b, policy, ws, sandbox.Command{
			Path: "sh", Args: []string{"-c", "echo ok > allowed.txt"},
		})
		data, err := os.ReadFile(filepath.Join(ws, "allowed.txt"))
		if err != nil || string(data) != "ok\n" {
			t.Fatalf("workspace write not visible: %q, err=%v", data, err)
		}

		escape := filepath.Join(outside, "escape.txt")
		if err := tryRun(t, b, policy, ws, sandbox.Command{
			Path: "sh", Args: []string{"-c", "echo bad > " + shellQuote(escape)},
		}); err == nil {
			t.Fatalf("write outside workspace %s succeeded", outside)
		}
		assertAbsent(t, escape)

		if err := tryRun(t, b, policy, ws, sandbox.Command{
			Path: "sh", Args: []string{"-c", "echo bad > .git/hacked"},
		}); err == nil {
			t.Fatal("write to .git inside workspace succeeded")
		}
		assertAbsent(t, filepath.Join(ws, ".git", "hacked"))
	})

	t.Run("approval amendment widens writable paths", func(t *testing.T) {
		requirePOSIXShell(t)
		b := factory(t)
		if !b.Info().Caps.WorkspaceWrite {
			t.Skip("backend does not enforce workspace-write")
		}
		ws := t.TempDir()
		outside := outsideDir(t)
		target := filepath.Join(outside, "shared.txt")
		// Enforcement is left empty: this suite is backend-neutral and each
		// backend applies its native mechanism.
		policy := sandbox.Policy{
			Filesystem: sandbox.FilesystemWorkspaceWrite,
			Network:    sandbox.NetworkOff,
		}
		cmd := sandbox.Command{Path: "sh", Args: []string{"-c", "echo shared > " + shellQuote(target)}}
		if err := tryRun(t, b, policy, ws, cmd); err == nil {
			t.Fatal("write before amendment succeeded")
		}
		policy = policy.Apply(sandbox.Amendment{AddWritablePaths: []string{outside}})
		runWrapped(t, b, policy, ws, cmd)
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("write after amendment not visible: %v", err)
		}
	})

	t.Run("network off blocks outbound connections", func(t *testing.T) {
		b := factory(t)
		if !b.Info().Caps.NetworkOff {
			t.Skip("backend does not enforce network off")
		}
		curl, err := exec.LookPath("curl")
		if err != nil {
			t.Skip("curl not available")
		}
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			_, _ = w.Write([]byte("ok"))
		}))
		defer srv.Close()

		policy := sandbox.Policy{Filesystem: sandbox.FilesystemWorkspaceWrite, Network: sandbox.NetworkOff}
		if err := tryRun(t, b, policy, t.TempDir(), sandbox.Command{
			Path: curl, Args: []string{"-fsS", "--max-time", "2", srv.URL},
		}); err == nil {
			t.Fatal("curl succeeded with network off")
		}
		if hits.Load() != 0 {
			t.Fatal("server received a request despite network off")
		}
	})

	t.Run("network allowlist restricts outbound connections", func(t *testing.T) {
		b := factory(t)
		if !b.Info().Caps.NetworkAllowlist {
			t.Skip("backend does not enforce network allowlist")
		}
		curl, err := exec.LookPath("curl")
		if err != nil {
			t.Skip("curl not available")
		}
		var allowedHits, blockedHits atomic.Int32
		allowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			allowedHits.Add(1)
			_, _ = w.Write([]byte("allowed"))
		}))
		defer allowed.Close()
		blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			blockedHits.Add(1)
			_, _ = w.Write([]byte("blocked"))
		}))
		defer blocked.Close()

		policy := sandbox.Policy{
			Filesystem: sandbox.FilesystemWorkspaceWrite,
			Network:    sandbox.NetworkAllowlist,
			Allowlist:  []string{"localhost:" + portOf(t, allowed.URL)},
		}
		runWrapped(t, b, policy, t.TempDir(), sandbox.Command{
			Path: curl, Args: []string{"-fsS", "--max-time", "2", "http://localhost:" + portOf(t, allowed.URL)},
		})
		if err := tryRun(t, b, policy, t.TempDir(), sandbox.Command{
			Path: curl, Args: []string{"-fsS", "--max-time", "2", "http://localhost:" + portOf(t, blocked.URL)},
		}); err == nil {
			t.Fatal("curl to non-allowlisted port succeeded")
		}
		if allowedHits.Load() != 1 || blockedHits.Load() != 0 {
			t.Fatalf("hits = allowed:%d blocked:%d, want 1 and 0", allowedHits.Load(), blockedHits.Load())
		}
	})
}

func runWrapped(t *testing.T, b sandbox.Backend, policy sandbox.Policy, workDir string, cmd sandbox.Command) {
	t.Helper()
	if err := tryRun(t, b, policy, workDir, cmd); err != nil {
		t.Fatalf("wrapped command failed: %v", err)
	}
}

func tryRun(t *testing.T, b sandbox.Backend, policy sandbox.Policy, workDir string, cmd sandbox.Command) error {
	t.Helper()
	ctx := context.Background()
	w, err := b.Wrap(ctx, policy, workDir, cmd)
	if err != nil {
		return err
	}
	defer w.Cleanup()
	if w.Cmd == nil {
		return errors.New("wrap returned nil command")
	}
	// The suite must be hermetic. A developer machine (or CI runner) with
	// http_proxy set would make curl send the allowlisted localhost request
	// through that proxy, which the sandbox blocks — the isolation is
	// correct, the test is wrong. Neutralize proxies for every child.
	w.Cmd.Env = scrubbedEnv(w.Cmd.Env)
	if w.Cmd.Stderr == nil {
		var stderr bytes.Buffer
		w.Cmd.Stderr = &stderr
		err := w.Cmd.Run()
		if err != nil && stderr.Len() > 0 {
			return fmt.Errorf("%w: %s", err, stderr.String())
		}
		return err
	}
	return w.Cmd.Run()
}

// scrubbedEnv returns the child environment with proxy variables removed, so
// network assertions test the sandbox rather than the host's proxy setup.
func scrubbedEnv(current []string) []string {
	base := current
	if len(base) == 0 {
		base = os.Environ()
	}
	out := make([]string, 0, len(base)+2)
	for _, kv := range base {
		name := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			name = kv[:i]
		}
		switch strings.ToLower(name) {
		case "http_proxy", "https_proxy", "all_proxy", "no_proxy":
			continue
		}
		out = append(out, kv)
	}
	return append(out, "NO_PROXY=*", "no_proxy=*")
}

func outsideDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home dir for outside-workspace test: %v", err)
	}
	dir, err := os.MkdirTemp(home, ".lipstick-sb-test-*")
	if err != nil {
		t.Skipf("cannot create temp dir outside workspace: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func assertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err == nil {
		t.Fatalf("%s exists, expected sandbox to block its creation", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat %s: %v", path, err)
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func requirePOSIXShell(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("conformance write test uses POSIX sh redirection")
	}
}

func trueCommand() sandbox.Command {
	if runtime.GOOS == "windows" {
		return sandbox.Command{Path: "cmd", Args: []string{"/c", "exit 0"}}
	}
	return sandbox.Command{Path: "sh", Args: []string{"-c", "true"}}
}

func echoEnvCommand() sandbox.Command {
	if runtime.GOOS == "windows" {
		return sandbox.Command{Path: "cmd", Args: []string{"/c", "echo hello-%SB_TEST_VALUE%"}}
	}
	return sandbox.Command{Path: "sh", Args: []string{"-c", `printf 'hello-%s' "$SB_TEST_VALUE"`}}
}

func portOf(t *testing.T, rawURL string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(rawURL[len("http://"):])
	if err != nil {
		t.Fatal(err)
	}
	return port
}
