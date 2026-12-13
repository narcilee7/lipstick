package container_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/sandbox"
	"github.com/lipstick-dev/lipstick/sandbox/conformance"
	"github.com/lipstick-dev/lipstick/sandbox/container"
)

// defaultTestImage has sh and curl at /usr/bin/curl, which is what the shared
// conformance suite needs (it runs host-resolved binaries inside the sandbox).
const defaultTestImage = "curlimages/curl:8.10.1"

func testImage() string {
	if img := os.Getenv("LIPSTICK_SANDBOX_IMAGE"); img != "" {
		return img
	}
	return defaultTestImage
}

// imagePresent avoids a network pull inside the test suite; CI can pre-pull or
// set LIPSTICK_SANDBOX_IMAGE.
func imagePresent(t *testing.T, image string) bool {
	t.Helper()
	bin, err := exec.LookPath("docker")
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5e9)
	defer cancel()
	return exec.CommandContext(ctx, bin, "image", "inspect", image).Run() == nil
}

func TestContainerBackendConformance(t *testing.T) {
	if runtime := os.Getenv("LIPSTICK_SKIP_CONTAINER_TESTS"); runtime != "" {
		t.Skip("container tests disabled")
	}
	image := testImage()
	if !imagePresent(t, image) {
		t.Skipf("image %s not present locally (docker pull it, or set LIPSTICK_SANDBOX_IMAGE)", image)
	}
	conformance.RunBackendSuite(t, func(t *testing.T) sandbox.Backend {
		b, err := container.New(container.Options{Image: image})
		if err != nil {
			if errors.Is(err, sandbox.ErrUnavailable) {
				t.Skipf("container runtime unavailable: %v", err)
			}
			t.Fatalf("container.New: %v", err)
		}
		t.Cleanup(func() { _ = b.Close(context.Background()) })
		return b
	})
}

func TestUnknownRuntime(t *testing.T) {
	_, err := container.New(container.Options{Runtime: "lipstick-nonexistent-runtime"})
	if !errors.Is(err, sandbox.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}

func TestAllowlistStartsEgressProxy(t *testing.T) {
	if !imagePresent(t, testImage()) {
		t.Skip("test image not present")
	}
	b, err := container.New(container.Options{Image: testImage()})
	if err != nil {
		t.Skipf("container runtime unavailable: %v", err)
	}
	defer func() { _ = b.Close(context.Background()) }()

	wrapped, err := b.Wrap(context.Background(), sandbox.Policy{
		Filesystem: sandbox.FilesystemWorkspaceWrite,
		Network:    sandbox.NetworkAllowlist,
		Allowlist:  []string{"example.com:443"},
	}, t.TempDir(), sandbox.Command{Path: "sh", Args: []string{"-c", "true"}})
	if err != nil {
		t.Fatal(err)
	}
	defer wrapped.Cleanup()
	joined := strings.Join(wrapped.Cmd.Args, " ")
	if !strings.Contains(joined, "HTTP_PROXY=") || !strings.Contains(joined, "host.docker.internal") {
		t.Fatalf("container was not pointed at the egress proxy:\n%s", joined)
	}
}

func TestCommandDirOutsideWorkspaceIsRejected(t *testing.T) {
	if !imagePresent(t, testImage()) {
		t.Skip("test image not present")
	}
	b, err := container.New(container.Options{Image: testImage()})
	if err != nil {
		t.Skipf("container runtime unavailable: %v", err)
	}
	defer func() { _ = b.Close(context.Background()) }()

	ws := t.TempDir()
	_, err = b.Wrap(context.Background(), sandbox.DefaultPolicy(), ws, sandbox.Command{
		Path: "sh", Args: []string{"-c", "true"}, Dir: filepath.Dir(ws),
	})
	if err == nil || !strings.Contains(err.Error(), "outside the workspace") {
		t.Fatalf("err = %v", err)
	}
}

// A remote daemon target is probed at construction: an unreachable cloud host
// fails at startup, not on the first command.
func TestRemoteDaemonUnreachable(t *testing.T) {
	_, err := container.New(container.Options{DockerHost: "tcp://127.0.0.1:1"})
	if err == nil {
		t.Fatal("unreachable remote daemon accepted")
	}
	if !strings.Contains(err.Error(), "daemon") && !errors.Is(err, sandbox.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}
