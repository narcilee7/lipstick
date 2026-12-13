// Package archtest holds architecture assertions: rules that are true today and
// that nothing in the compiler prevents from rotting.
//
// These are the two facts the architecture doc claims and a reviewer cannot
// verify by reading (documents/archirecture §13): there is exactly one
// composition root, and the contract packages stay free of third-party
// dependencies. Both are cheap to state and expensive to notice late — a core
// package quietly importing an SDK is the kind of drift that turns "embeddable"
// into a rewrite.
//
// The rules are evaluated over `go list` output rather than by parsing imports
// with x/tools: the toolchain already knows the graph, and this keeps the check
// dependency-free.
package archtest

import (
	"fmt"
	"sort"
	"strings"
)

// Graph maps a module-local package (short form, e.g. "host" or
// "harness/pi") to the packages it imports. Module-local imports use the
// "lipstick/" prefix; third-party imports are kept as-is, because "core has no
// third-party imports" needs to see them.
type Graph map[string][]string

// corePackages are the contract and port packages. They must remain pure: no
// third-party imports, so anything can embed lipstick without dragging in an
// SDK. Keep in sync with documents/archirecture §13.
var corePackages = map[string]bool{
	"protocol":            true,
	"agent":               true,
	"connector":           true,
	"resource":            true,
	"resource/binder":     true,
	"capability":          true,
	"storage":             true,
	"storage/mem":         true,
	"storage/conformance": true,
	"policy":              true,
	"harness":             true,
	"channel":             true,
	"assembly":            true,
	"redact":              true,
	// storage/sqlite is a *backend*: it may use its driver (GORM, goose).
	// The rule is about contracts, not implementations.
}

// compositionRoot is the single place that wires concrete implementations
// together (ADR-0025). Only delivery layers may import it.
const compositionRoot = "compose"

// Violation is one broken rule, addressed to a package that can be fixed.
type Violation struct {
	Package string
	Rule    string
	Detail  string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s: %s (%s)", v.Package, v.Rule, v.Detail)
}

// Check evaluates every rule and returns the violations in a stable order.
func Check(g Graph) []Violation {
	var out []Violation

	for pkg, imports := range g {
		if isThirdParty(pkg) {
			continue // only the shape of our own packages is our business
		}
		short := strings.TrimPrefix(pkg, "lipstick/")

		// 1. Only delivery layers may import the composition root.
		if !strings.HasPrefix(short, "apps/") && !strings.HasPrefix(short, "internal/archtest") {
			if containsPackage(imports, "lipstick/"+compositionRoot) {
				out = append(out, Violation{short, "composition root",
					"imports compose; only apps/ may wire concrete implementations"})
			}
		}

		// 2. Nothing under the framework may import the delivery layer.
		if !strings.HasPrefix(short, "apps/") {
			for _, imp := range imports {
				if strings.HasPrefix(imp, "lipstick/apps/") {
					out = append(out, Violation{short, "layering",
						"imports " + imp + "; the framework must not depend on delivery"})
				}
			}
		}

		// 3. Contract packages stay free of third-party dependencies — and stay
		// free of them transitively. Direct imports are the easy half: a core
		// package that imports another core package which imports a driver
		// (credential → keyring) is just as un-embeddable, and the compiler has
		// nothing to say about it. This rule was written after exactly that
		// mistake (connector → credential) was caught by reading, not by CI.
		if corePackages[short] {
			for _, imp := range imports {
				if isThirdParty(imp) {
					out = append(out, Violation{short, "core purity",
						"imports third-party " + imp})
				}
			}
			for _, path := range transitiveThirdParty(g, short) {
				out = append(out, Violation{short, "core purity",
					"reaches third-party " + path + " transitively"})
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Package != out[j].Package {
			return out[i].Package < out[j].Package
		}
		return out[i].Rule < out[j].Rule
	})
	return out
}

// transitiveThirdParty walks the module-local import graph from a package and
// returns the third-party packages reachable through it, sorted.
func transitiveThirdParty(g Graph, from string) []string {
	seen := map[string]bool{from: true}
	third := map[string]bool{}
	queue := []string{from}
	for len(queue) > 0 {
		pkg := queue[0]
		queue = queue[1:]
		for _, imp := range g[pkg] {
			if isThirdParty(imp) {
				third[imp] = true
				continue
			}
			local := strings.TrimPrefix(imp, "lipstick/")
			if seen[local] {
				continue
			}
			seen[local] = true
			queue = append(queue, local)
		}
	}
	out := make([]string, 0, len(third))
	for imp := range third {
		out = append(out, imp)
	}
	sort.Strings(out)
	return out
}

// isThirdParty reports whether an import path is outside the standard library and
// outside this module.
func isThirdParty(imp string) bool {
	if strings.HasPrefix(imp, "lipstick/") || strings.HasPrefix(imp, "github.com/lipstick-dev/lipstick/") {
		return false
	}
	// Standard library paths have a dotless first element (or are "C", which
	// we never use).
	first := imp
	if i := strings.IndexByte(imp, '/'); i >= 0 {
		first = imp[:i]
	}
	return strings.Contains(first, ".")
}

func containsPackage(imports []string, want string) bool {
	for _, imp := range imports {
		if imp == want {
			return true
		}
	}
	return false
}
