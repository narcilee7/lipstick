//go:build !unix

package probe

import "os/exec"

// isolate is a no-op where process groups are not a thing; the probe still
// bounds the engine's own process, just not its children.
func isolate(cmd *exec.Cmd) {}

func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
