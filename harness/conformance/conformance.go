// Package conformance is the shared harness contract suite.
//
// The other layers (storage, channel, environment, sandbox) all have one suite
// every backend runs; harness had only per-driver stubs. This package holds the
// engine-neutral parts of the contract:
//
//   - capability claims must be backed by an implementation (ADR-0014);
//   - a run's event stream has a fixed shape (ADR-0026);
//   - a provider's lifecycle works end to end.
//
// What it deliberately does not do: replay each engine's recorded wire format.
// That requires pinned binaries and per-driver transcripts, and belongs to the
// driver packages until a version-pin matrix exists.
package conformance

import (
	"context"
	"testing"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/protocol"
)

// VerifyClaims fails when a capability is declared without the interface or
// wiring that backs it. Pass any runtime and bound session from the driver;
// only the claims that are set are checked.
func VerifyClaims(t *testing.T, caps harness.CapabilitySet, runtime harness.Runtime, session harness.BoundSession) {
	t.Helper()

	if caps.SessionResume {
		if _, ok := runtime.(harness.Resumable); !ok {
			t.Error("claims session resume without Resumable")
		}
	}
	if caps.SessionFork {
		if _, ok := runtime.(harness.Forkable); !ok {
			t.Error("claims session fork without Forkable")
		}
	}
	if caps.ModelSwitch {
		if _, ok := runtime.(harness.ModelSwitchable); !ok {
			t.Error("claims model switch without ModelSwitchable")
		}
	}
	if caps.Steering == "single" || caps.Steering == "queued" {
		if _, ok := session.(harness.Steerable); !ok {
			t.Error("claims steering without Steerable")
		}
	}
	if caps.Compaction {
		if _, ok := session.(harness.CompactionControl); !ok {
			t.Error("claims compaction without CompactionControl")
		}
	}
	if caps.SandboxPolicyInjection {
		if _, ok := session.(harness.SandboxConfigurable); !ok {
			t.Error("claims sandbox policy injection without SandboxConfigurable")
		}
	}
}

// CheckRunStream validates one run's canonical event stream:
//
//   - it opens with system_init (the contract says the first event of a run);
//   - it ends with turn_completed inside the run stream;
//   - no event follows turn_completed;
//   - durable events carry no Seq before the host assigns one (drivers must not
//     invent sequence numbers).
func CheckRunStream(t *testing.T, events []protocol.Event) {
	t.Helper()
	if len(events) == 0 {
		t.Fatal("run produced no events")
	}
	if events[0].Type != protocol.EventSystemInit {
		t.Fatalf("first event = %s, want system_init", events[0].Type)
	}
	sawTurn := false
	for i, ev := range events {
		if sawTurn {
			t.Fatalf("event %s after turn_completed", ev.Type)
		}
		if ev.Type == protocol.EventTurnCompleted {
			sawTurn = true
		}
		if ev.Seq != nil {
			t.Fatalf("driver assigned a sequence number to %s at %d", ev.Type, i)
		}
	}
	if !sawTurn {
		t.Fatal("run ended without turn_completed")
	}
}

// RunProviderSuite drives one provider through the contract: start, open a
// session, run a turn, cancel. It is usable by any provider that can start
// without external credentials (fake always can; real engines need a pinned
// binary and are covered by their transcript tests).
func RunProviderSuite(t *testing.T, provider harness.Provider) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30_000_000_000) // 30s
	defer cancel()

	rt, err := provider.Start(ctx, harness.RuntimeSpec{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close(context.Background()) })

	caps := rt.Capabilities()
	if caps == (harness.CapabilitySet{}) {
		t.Error("empty capability set: a driver must report what it wires")
	}

	sess, err := rt.NewSession(ctx, harness.SessionSpec{ID: "conformance", Name: "conformance"})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close(context.Background()) })

	VerifyClaims(t, caps, rt, sess)

	run, err := sess.Run(ctx, protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: "conformance"}},
	}}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var events []protocol.Event
	for ev := range run.Events() {
		events = append(events, ev)
	}
	if _, werr := run.Wait(); werr != nil {
		t.Fatalf("Wait: %v", werr)
	}
	CheckRunStream(t, events)

	// Some engines learn their session ref from the init frame, so the ref is
	// checked after the first run rather than at open time.
	if ref := sess.Ref(); ref.Driver == "" || ref.Value == "" {
		t.Errorf("SessionRef = %+v, want driver and value", ref)
	}

	if err := run.Cancel(ctx); err != nil {
		t.Errorf("Cancel after completion: %v", err)
	}
}
