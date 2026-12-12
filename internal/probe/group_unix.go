//go:build unix

package probe

import (
	"os/exec"
	"syscall"
)

// isolate puts the probe in its own process group.
//
// Without this, the deadline only kills the shell that ran --version: a child
// it spawned keeps the output pipe open, and CombinedOutput waits for that pipe
// rather than for the context. The measured symptom was a "5s timeout" that
// took 5.16s because the script's `sleep` outlived the shell — harmless there,
// not harmless for an engine that forks a daemon during --version.
func isolate(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// killGroup kills the process and everything it started.
func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
