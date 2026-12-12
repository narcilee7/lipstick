package pipeline

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/harness/claude"
	"github.com/lipstick-dev/lipstick/harness/codex"
	"github.com/lipstick-dev/lipstick/harness/fake"
	"github.com/lipstick-dev/lipstick/harness/pi"
	"github.com/lipstick-dev/lipstick/resource/binder"
)

// knownHarnesses lists the engines with a placement profile, for error messages.
func knownHarnesses() []string {
	profiles := binder.Profiles()
	out := make([]string, 0, len(profiles))
	for name := range profiles {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// newProvider builds the driver for an engine. This is the one place the
// pipeline knows concrete drivers; everything else talks to harness.Provider.
func newProvider(name, binary string) (harness.Provider, error) {
	switch name {
	case "fake":
		return fake.New(), nil
	case "pi":
		return pi.New(pi.Options{Path: binary}), nil
	case "claude":
		return claude.New(claude.Options{Path: binary}), nil
	case "codex":
		return codex.New(codex.Options{Path: binary}), nil
	default:
		return nil, fmt.Errorf("unknown harness %q (known: %s)", name, strings.Join(knownHarnesses(), ", "))
	}
}
