package fake_test

import (
	"context"
	"testing"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/harness/conformance"
	"github.com/lipstick-dev/lipstick/harness/fake"
	"github.com/lipstick-dev/lipstick/protocol"
)

// The fake is the suite's reference implementation: whatever the shared
// assertions demand of a real engine, they must also hold here, or the suite is
// describing a contract nothing satisfies.
func TestScriptedToolTurnSatisfiesTheConformanceChecks(t *testing.T) {
	driver := fake.New()
	driver.Script = fake.ToolTurnScript()

	rt, err := driver.Start(context.Background(), harness.RuntimeSpec{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close(context.Background()) }()

	sess, err := rt.NewSession(context.Background(), harness.SessionSpec{ID: "conf"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := sess.Run(context.Background(), protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: "do something"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	var events []protocol.Event
	for ev := range run.Events() {
		events = append(events, ev)
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}

	conformance.CheckRunStream(t, events)
	conformance.ToolActivity(t, events)
}
