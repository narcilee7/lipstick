//go:build !darwin && !linux && !windows

package host

import (
	"fmt"
	"runtime"

	"github.com/lipstick-dev/lipstick/sandbox"
)

func newPlatform(_ Options) (platform, error) {
	return nil, fmt.Errorf("%w: no host sandbox driver for GOOS=%s (use a container or cloud sandbox backend)", sandbox.ErrUnavailable, runtime.GOOS)
}
