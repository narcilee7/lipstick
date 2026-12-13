//go:build !linux

package process

import "os/exec"

// setParentDeath is a no-op where the kernel cannot report a parent death
// (macOS, the BSDs, Windows). The process group is still terminated on every
// graceful path (Proc.Terminate), so this only concerns a hard kill of lipstick
// itself — a hole this platform leaves, documented in ADR-0042.
func setParentDeath(cmd *exec.Cmd) {}
