package fake_test

import (
	"context"
	"testing"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/harness/fake"
	"github.com/lipstick-dev/lipstick/protocol"
)

func TestDriverEcho(t *testing.T) {
	ctx := context.Background()
	driver := fake.New()

	rt, err := driver.Start(ctx, harness.RuntimeSpec{})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close(ctx)

	sess, err := rt.NewSession(ctx, harness.SessionSpec{ID: "s1", Name: "test"})
	if err != nil {
		t.Fatal(err)
	}

	run, err := sess.Run(ctx, protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: "hello"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}

	var types []protocol.EventType
	for ev := range run.Events() {
		types = append(types, ev.Type)
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}

	want := []protocol.EventType{protocol.EventSystemInit, protocol.EventTextDelta, protocol.EventTurnCompleted}
	if len(types) != len(want) {
		t.Fatalf("events = %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("events = %v, want %v", types, want)
		}
	}
}
