package harness_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/harness"
)

// EnvList feeds a definition's environment into a spawned process; ordering must
// be deterministic or transcripts and tests become flaky.
//
// This test used to assert that EnvList returned *only* the declared variables,
// which is what the implementation did and why every engine died without a PATH
// the moment a definition declared one env entry. A test that encodes the bug
// is worse than no test; the expectation now is "the definition's entries, in
// order, on top of the inherited ones".
func TestEnvListIsSorted(t *testing.T) {
	got := harness.EnvList(map[string]string{"B": "2", "A": "1", "C": "3"})
	want := []string{"A=1", "B=2", "C=3"}
	if len(got) < len(want) {
		t.Fatalf("EnvList = %v, want at least %v", got, want)
	}
	// The definition's entries are last, sorted, and win over inherited values
	// with the same name (exec keeps the later duplicate).
	tail := got[len(got)-3:]
	if !reflect.DeepEqual(tail, want) {
		t.Fatalf("definition env tail = %v, want %v", tail, want)
	}
	if strings.Contains(strings.Join(got[:len(got)-3], "\n"), "A=1") {
		t.Fatalf("inherited environment already contained A=1; the test cannot tell layers apart: %v", got)
	}
	if harness.EnvList(nil) != nil {
		t.Fatal("empty env should be nil so the child inherits")
	}
}

func TestCapabilityMapSnapshot(t *testing.T) {
	c := harness.CapabilitySet{Streaming: true, Steering: "queued", Approval: "intercept", SessionResume: true}
	m := c.Map()
	if !m["streaming"] || !m["steering"] || !m["approval"] || !m["session_resume"] {
		t.Fatalf("map = %v", m)
	}
	if m["session_fork"] || m["compaction"] {
		t.Fatalf("unclaimed capability appears in the snapshot: %v", m)
	}
	if (harness.CapabilitySet{Steering: "none", Approval: "none"}).Map()["steering"] {
		t.Fatal("steering=none reported as a capability")
	}
}

// A definition's `env:` is an override, not the whole environment.
//
// This was a real bug with a confusing symptom: passing only the declared
// variables started every engine without PATH or HOME, so the process died
// instantly and the writer reported "run: write |1: file already closed". It
// was found by running an agent whose definition declared one env entry — the
// fake harness never noticed, because it is not a program.
func TestEnvListLayersOverTheInheritedEnvironment(t *testing.T) {
	t.Setenv("LIPSTICK_TEST_INHERITED", "kept")

	got := harness.EnvList(map[string]string{"MY_API_TOKEN": "tok", "AAA": "1"})
	if got == nil {
		t.Fatal("no environment for a definition that declares one")
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{"LIPSTICK_TEST_INHERITED=kept", "MY_API_TOKEN=tok", "AAA=1"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("env is missing %q:\n%s", want, joined)
		}
	}
	// Inherited entries first: without PATH an engine cannot start at all.
	if !strings.Contains(joined, "PATH=") {
		t.Fatal("PATH was dropped: the engine cannot start without it")
	}
}
