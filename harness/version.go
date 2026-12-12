package harness

// Version gating. Info().PinnedVersion and SupportedRange are the driver's
// contract with the engine build it was verified against; a driver that never
// checks them is only pinning in its documentation.
//
// The range grammar is deliberately small: space-separated comparators ANDed
// together (>=1.2.0 <2.0.0), "=" / "!=" and "*". No dependency, no caret/tilde
// sugar: a range nobody can read is a range nobody will maintain.

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Version is a parsed engine version. Prerelease/build metadata is ignored for
// comparison: a driver is compatible with the release line, and silently
// accepting prereleases would defeat pinning.
type Version struct {
	Major, Minor, Patch int
	Raw                 string
}

func (v Version) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

// Compare returns -1, 0 or 1.
func (v Version) Compare(o Version) int {
	switch {
	case v.Major != o.Major:
		return sign(v.Major - o.Major)
	case v.Minor != o.Minor:
		return sign(v.Minor - o.Minor)
	default:
		return sign(v.Patch - o.Patch)
	}
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	default:
		return 0
	}
}

// ParseVersion finds the first version-shaped token in s. Engine banners look
// like "pi 1.2.3", "codex-cli 0.167.0" or "2.1.0 (Claude Code)", so anchoring
// on the whole string would never match.
func ParseVersion(s string) (Version, error) {
	for _, token := range strings.Fields(s) {
		token = strings.TrimPrefix(token, "v")
		token = strings.TrimSuffix(token, ",")
		// Stop at a prerelease/build separator.
		if i := strings.IndexAny(token, "-+"); i > 0 {
			token = token[:i]
		}
		parts := strings.Split(token, ".")
		if len(parts) < 2 || len(parts) > 3 {
			continue
		}
		nums := make([]int, 3)
		ok := true
		for i, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil {
				ok = false
				break
			}
			nums[i] = n
		}
		if ok {
			return Version{Major: nums[0], Minor: nums[1], Patch: nums[2], Raw: s}, nil
		}
	}
	return Version{}, fmt.Errorf("harness: no version in %q", s)
}

type constraint struct {
	op string
	v  Version
}

// Range is a conjunction of constraints. An empty range matches everything
// (the driver has not measured a range yet); "*" does the same explicitly.
type Range struct {
	constraints []constraint
}

// ParseRange parses ">=1.2.0 <2.0.0", "=1.2.3", "!=1.2.3", "*" or "".
func ParseRange(s string) (Range, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "*" {
		return Range{}, nil
	}
	var r Range
	for _, field := range strings.Fields(s) {
		if field == "*" {
			continue
		}
		op := ""
		for _, candidate := range []string{">=", "<=", "!=", "==", ">", "<", "="} {
			if strings.HasPrefix(field, candidate) {
				op = candidate
				field = strings.TrimPrefix(field, candidate)
				break
			}
		}
		if op == "==" {
			op = "="
		}
		v, err := ParseVersion(field)
		if err != nil {
			return Range{}, fmt.Errorf("harness: range %q: %w", s, err)
		}
		r.constraints = append(r.constraints, constraint{op: op, v: v})
	}
	return r, nil
}

// Contains reports whether v satisfies every constraint.
func (r Range) Contains(v Version) bool {
	for _, c := range r.constraints {
		cmp := v.Compare(c.v)
		switch c.op {
		case "":
			// Bare version means equality, matching semver shorthand.
			if cmp != 0 {
				return false
			}
		case "=":
			if cmp != 0 {
				return false
			}
		case "!=":
			if cmp == 0 {
				return false
			}
		case ">":
			if cmp <= 0 {
				return false
			}
		case ">=":
			if cmp < 0 {
				return false
			}
		case "<":
			if cmp >= 0 {
				return false
			}
		case "<=":
			if cmp > 0 {
				return false
			}
		}
	}
	return true
}

// EnforceVersion checks an engine banner against the driver's contract.
//
// Empty SupportedRange means "not measured": no gate. A mismatch fails the
// start with an actionable message; LIPSTICK_UNSAFE_HARNESS=1 is the explicit
// escape hatch (a user may know better than the pin, but not silently).
func EnforceVersion(banner, pinned, supported string) error {
	if strings.TrimSpace(supported) == "" {
		return nil
	}
	actual, err := ParseVersion(banner)
	if err != nil {
		return fmt.Errorf("harness: cannot read engine version from %q: %w", banner, err)
	}
	rng, err := ParseRange(supported)
	if err != nil {
		return err
	}
	if rng.Contains(actual) {
		return nil
	}
	if os.Getenv("LIPSTICK_UNSAFE_HARNESS") == "1" {
		return nil
	}
	pin := pinned
	if pin == "" {
		pin = "unknown"
	}
	return fmt.Errorf("harness: engine version %s is outside the supported range %q (pinned %s); "+
		"set LIPSTICK_UNSAFE_HARNESS=1 to override", actual, supported, pin)
}
