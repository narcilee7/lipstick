package conformance

// The suite is only a defence if every driver runs it. `ToolActivity` is a
// function a driver's test has to call, and "somebody will remember" is not a
// mechanism — three drivers shipped without these events, one of them for
// months, and every run of the suite was green.
//
// So this file checks the shape of the driver packages themselves: every
// directory under harness/ that has tests must reference ToolActivity. A new
// driver that forgets to wire the assertion fails here, with the reason.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEveryDriverRunsTheToolActivityCheck(t *testing.T) {
	root := filepath.Join("..")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Skipf("cannot read driver packages: %v", err)
	}

	checked := 0
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "conformance" {
			continue
		}
		dir := filepath.Join(root, e.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		hasTests, calls := false, false
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), "_test.go") {
				continue
			}
			hasTests = true
			body, err := os.ReadFile(filepath.Join(dir, f.Name()))
			if err != nil {
				t.Fatalf("read %s: %v", f.Name(), err)
			}
			if strings.Contains(string(body), "conformance.ToolActivity(") {
				calls = true
			}
		}
		if !hasTests {
			continue // a package without tests has nothing to wire yet
		}
		checked++
		if !calls {
			t.Errorf("harness/%s never calls conformance.ToolActivity: a run there can drop tool calls and usage and stay green",
				e.Name())
		}
	}
	if checked == 0 {
		t.Fatal("no driver packages were checked")
	}
}
