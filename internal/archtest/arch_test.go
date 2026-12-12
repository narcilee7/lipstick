package archtest_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/internal/archtest"
)

// The real graph: every rule must hold for the repository as it is now.
//
// This is the check that keeps §13 honest. When it fails, the fix is either the
// import or the architecture document — never the test.
func TestRepositoryHasNoArchitectureViolations(t *testing.T) {
	g := loadGraph(t)
	if len(g) == 0 {
		t.Skip("go list produced no packages")
	}
	v := archtest.Check(g)
	if len(v) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString("architecture violations:\n")
	for _, x := range v {
		b.WriteString("  " + x.String() + "\n")
	}
	t.Fatal(b.String())
}

// The rules must actually catch what they claim, otherwise a green run means
// nothing.
func TestRulesCatchViolations(t *testing.T) {
	cases := []struct {
		name  string
		graph archtest.Graph
		rule  string
	}{
		{
			name: "core reaching a driver through another core package",
			graph: archtest.Graph{
				"connector":  {"lipstick/credential"},
				"credential": {"github.com/99designs/keyring"},
			},
			rule: "core purity",
		},
		{
			name: "framework importing the composition root",
			graph: archtest.Graph{
				"host": {"lipstick/compose", "lipstick/protocol"},
			},
			rule: "composition root",
		},
		{
			name: "framework importing the delivery layer",
			graph: archtest.Graph{
				"storage": {"lipstick/apps/cli", "lipstick/protocol"},
			},
			rule: "layering",
		},
		{
			name: "core package taking a third-party dependency",
			graph: archtest.Graph{
				"protocol": {"encoding/json", "github.com/some/sdk"},
			},
			rule: "core purity",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := archtest.Check(tc.graph)
			if len(v) == 0 {
				t.Fatalf("no violation reported for %s", tc.name)
			}
			if v[0].Rule != tc.rule {
				t.Fatalf("rule = %q, want %q", v[0].Rule, tc.rule)
			}
		})
	}
}

// Delivery may import the composition root, and core packages may import each
// other: the rules must not be so broad that they forbid the architecture.
func TestAllowedEdgesAreNotViolations(t *testing.T) {
	g := archtest.Graph{
		"apps/cli":       {"lipstick/compose", "lipstick/protocol"},
		"compose":        {"lipstick/host", "lipstick/harness/pi"},
		"host":           {"lipstick/harness", "lipstick/storage"},
		"protocol":       {"encoding/json", "time"},
		"storage/sqlite": {"gorm.io/gorm"}, // a backend may use its driver
	}
	if v := archtest.Check(g); len(v) != 0 {
		t.Fatalf("allowed edges reported as violations: %v", v)
	}
}

// loadGraph asks the toolchain for the real import graph and normalizes module
// paths to the short form the rules use.
func loadGraph(t *testing.T) archtest.Graph {
	t.Helper()
	cmd := exec.Command("go", "list", "-f", "{{.ImportPath}}|{{join .Imports \" \"}}", "./...")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("go list unavailable: %v", err)
	}
	const mod = "github.com/lipstick-dev/lipstick"
	g := archtest.Graph{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		path, rest, _ := strings.Cut(line, "|")
		if !strings.HasPrefix(path, mod) {
			continue
		}
		short := strings.TrimPrefix(strings.TrimPrefix(path, mod), "/")
		var imports []string
		for _, imp := range strings.Fields(rest) {
			if strings.HasPrefix(imp, mod) {
				imports = append(imports, "lipstick/"+strings.TrimPrefix(strings.TrimPrefix(imp, mod), "/"))
				continue
			}
			imports = append(imports, imp)
		}
		g[short] = imports
	}
	return g
}
