//go:build windows

package host

import (
	"fmt"

	"github.com/lipstick-dev/lipstick/sandbox"
)

// Windows native sandboxing requires restricted tokens, per-directory DACLs,
// and Windows Filtering Platform firewall rules (the Codex Windows backend).
// Until that driver lands, report ErrUnavailable explicitly instead of
// pretending bwrap exists; hosts should run inside WSL2 or a container/cloud
// backend on Windows machines.
func newPlatform(_ Options) (platform, error) {
	return nil, fmt.Errorf("%w: native Windows host sandbox (restricted token + DACL + firewall) is not implemented yet; run inside WSL2 or use a container/cloud sandbox backend", sandbox.ErrUnavailable)
}
