//go:build unix

package process

import (
	"errors"
	"os/exec"
	"syscall"
)

var errProcessDone = errors.New("process: already exited")

func applySysProcAttr(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// signalGroup signals the child's process group; sig true means SIGKILL,
// false means SIGTERM.
func signalGroup(cmd *exec.Cmd, sig bool) error {
	if cmd.Process == nil {
		return errProcessDone
	}
	s := syscall.SIGTERM
	if sig {
		s = syscall.SIGKILL
	}
	if err := syscall.Kill(-cmd.Process.Pid, s); err != nil {
		return err
	}
	return nil
}
