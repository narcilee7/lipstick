//go:build linux

package process

import (
	"os/exec"
	"syscall"
)

// setParentDeath asks the kernel to SIGKILL the child when this process dies.
//
// The gap it closes: a harness runs in its own process group (Setpgid), so the
// terminal's signals never reach it, and a SIGKILL of lipstick runs no deferred
// cleanup. Without this, `kill -9 lipstick` leaves the engine — and everything
// the engine spawned — running forever, invisible to the daemon that is gone.
//
// The guarantee is Linux's, not portable: macOS has no equivalent, so there the
// group is only cleaned up on a graceful exit, and a hard death can orphan it.
// That asymmetry is documented rather than papered over.
func setParentDeath(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}
