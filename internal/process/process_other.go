//go:build !unix

package process

import (
	"errors"
	"os"
	"os/exec"
)

var errProcessDone = errors.New("process: already exited")

func applySysProcAttr(cmd *exec.Cmd) {}

// signalGroup falls back to signaling the direct child only.
func signalGroup(cmd *exec.Cmd, sig bool) error {
	if cmd.Process == nil {
		return errProcessDone
	}
	var err error
	if sig {
		err = cmd.Process.Kill()
	} else {
		err = cmd.Process.Signal(os.Interrupt)
	}
	return err
}
