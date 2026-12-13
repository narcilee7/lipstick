package process_test

// The process tree is the part of shutdown nobody sees until it is missing: a
// harness that outlives lipstick keeps the workspace, the MCP socket and the
// model credentials. These tests pin both halves — the graceful path on every
// platform, the hard-kill path where the kernel offers one.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/internal/process"
)

const helperEnv = "LIPSTICK_PROCESS_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		// Helper mode: start a supervised long-lived child, report its pid, and
		// wait to be killed. It is the parent whose death must take the child.
		proc, err := process.Start(process.Spec{Path: "sleep", Args: []string{"60"}})
		if err != nil {
			os.Exit(3)
		}
		os.Stdout.WriteString("PID:" + itoa(proc.PID()) + "\n")
		os.Stdout.Sync()
		time.Sleep(60 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// alive reports a *running* process. Signal 0 alone is not enough: a killed
// child whose parent is gone is reparented to PID 1, and where PID 1 is not an
// init that reaps (a container running a bare shell), it stays as a zombie that
// kill(0) still reports. Measured in a golang:1.26 container, where the test
// would otherwise fail on a child that had in fact been killed.
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return true // no ps entry to inspect: trust kill(0)
	}
	return !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

// groupAlive reports whether any live (non-zombie) process belongs to pgid.
func groupAlive(pgid int) bool {
	out, err := exec.Command("ps", "-ax", "-o", "pgid=,stat=").Output()
	if err != nil {
		return syscall.Kill(-pgid, 0) == nil
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		if fields[0] != strconv.Itoa(pgid) {
			continue
		}
		if !strings.HasPrefix(fields[1], "Z") {
			return true
		}
	}
	return false
}

// Terminate must take the whole group. Closing stdin is a request, not a
// promise: an engine that ignores it still owns its tool processes, and those
// are the ones that keep writing to the workspace.
func TestTerminateStopsTheWholeGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups are a unix concept; the Windows path kills one process")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "engine")
	// A child that ignores its stdin and does not exit on its own, plus a
	// grandchild: what a harness running one long tool looks like.
	body := "#!/bin/sh\nsleep 60 &\nsleep 60\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	proc, err := process.Start(process.Spec{Path: script})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond) // let the script spawn its child

	// The child is a group leader, so "the group is gone" is exactly the
	// question. Terminate returns the exit status of a process it killed on
	// purpose, which is not a failure of the termination.
	_ = proc.Terminate(300 * time.Millisecond)

	if groupAlive(proc.PID()) {
		t.Fatalf("process group %d survived Terminate", proc.PID())
	}
	if out, err := exec.Command("pgrep", "-f", script).Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		t.Fatalf("processes still match the engine script: %s", strings.TrimSpace(string(out)))
	}
}

// On Linux the kernel kills the supervised child when lipstick itself is
// SIGKILLed. This is the only defence against `kill -9` of the parent: no
// defer, no handler, no cleanup code runs.
func TestHardKilledParentTakesItsChildWithIt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("parent-death signal is a Linux facility; elsewhere a hard kill can orphan the group (ADR-0042)")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self)
	helper.Env = append(os.Environ(), helperEnv+"=1")
	stdout, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = helper.Process.Kill() }()

	buf := make([]byte, 64)
	n, err := stdout.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(buf[:n]))
	if !strings.HasPrefix(line, "PID:") {
		t.Fatalf("helper output = %q", line)
	}
	child := 0
	for _, r := range line[len("PID:"):] {
		child = child*10 + int(r-'0')
	}
	if child == 0 || !alive(child) {
		t.Fatalf("helper child %d is not running", child)
	}

	if err := helper.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_, _ = helper.Process.Wait()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !alive(child) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("SIGKILL of the parent left child %d running", child)
}
