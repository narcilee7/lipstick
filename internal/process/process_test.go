package process

import (
	"bufio"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestEchoAndOrderlyShutdown(t *testing.T) {
	p, err := Start(Spec{Path: "cat"})
	if err != nil {
		t.Skipf("cat unavailable: %v", err)
	}

	if _, err := p.Stdin().Write([]byte("ping\n")); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(p.Stdout())
	line, err := r.ReadString('\n')
	if err != nil || line != "ping\n" {
		t.Fatalf("echo = %q, err = %v", line, err)
	}

	done := make(chan error, 1)
	go func() { done <- p.Terminate(2 * time.Second) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("terminate: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("terminate did not finish")
	}
}

func TestTerminateKillsUnresponsiveChild(t *testing.T) {
	p, err := Start(Spec{Path: "sleep", Args: []string{"60"}})
	if err != nil {
		t.Skipf("sleep unavailable: %v", err)
	}
	// Terminate returns the final exit status; a SIGKILLed process is
	// expected to report a non-nil error.
	_ = p.Terminate(200 * time.Millisecond)
	if err := p.Wait(); err == nil {
		t.Fatal("expected non-zero exit after SIGKILL")
	}
}

func TestStartError(t *testing.T) {
	_, err := Start(Spec{Path: "/nonexistent/lipstick-binary"})
	if err == nil {
		t.Fatal("expected error for missing binary")
	}
}

func TestStderrCaptured(t *testing.T) {
	p, err := Start(Spec{Path: "sh", Args: []string{"-c", "echo oops >&2; sleep 0.1"}})
	if err != nil {
		t.Skipf("sh unavailable: %v", err)
	}
	p.Wait()
	if !strings.Contains(p.StderrTail(), "oops") {
		t.Fatalf("stderr tail = %q", p.StderrTail())
	}
}

// A wrapper is how a sandbox gets around a harness process without the driver
// knowing. It must replace the command, run its cleanup after exit, and fail
// loudly rather than start an unenforced process.
func TestWrapReplacesCommandAndCleansUp(t *testing.T) {
	cleaned := false
	p, err := Start(Spec{
		Path: "/nonexistent/harness",
		Wrap: func(*exec.Cmd) (*exec.Cmd, func(), error) {
			return exec.Command("sh", "-c", "echo wrapped"), func() { cleaned = true }, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(p.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "wrapped" {
		t.Fatalf("stdout = %q", out)
	}
	if !cleaned {
		t.Fatal("wrapper cleanup did not run after exit")
	}
}

func TestWrapErrorPreventsStart(t *testing.T) {
	_, err := Start(Spec{
		Path: "sh",
		Wrap: func(*exec.Cmd) (*exec.Cmd, func(), error) {
			return nil, nil, errors.New("sandbox unavailable")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "sandbox unavailable") {
		t.Fatalf("err = %v", err)
	}
}
