package harness_test

import (
	"reflect"
	"testing"

	"github.com/lipstick-dev/lipstick/harness"
)

// EnvList feeds a definition's environment into a spawned process; ordering must
// be deterministic or transcripts and tests become flaky.
func TestEnvListIsSorted(t *testing.T) {
	got := harness.EnvList(map[string]string{"B": "2", "A": "1", "C": "3"})
	want := []string{"A=1", "B=2", "C=3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("EnvList = %v, want %v", got, want)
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
