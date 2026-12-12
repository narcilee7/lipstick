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
	"encoding/json"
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

// ToolActivity validates the part of a run that a session log is *for*: what
// the agent did, and what it cost.
//
// It exists because the same class of bug hit all three real drivers in one
// week, and each time the suite stayed green: Pi mapped 3 of 11 event types,
// Codex read a field that does not exist (`item.itemType`), and Claude recorded
// tool results with no name, with the output JSON-quoted, and with failures
// labelled completed. None of those are visible in a stream that only checks
// "opens with system_init, ends with turn_completed". A run that performed
// actions and reports none of them is not a passing run; it is a log that a
// person will later trust and be wrong about.
//
// Every driver test calls this with events produced from recorded wire frames
// (see coverage_test.go, which fails if a driver package stops calling it).
func ToolActivity(t *testing.T, events []protocol.Event) {
	t.Helper()

	type call struct {
		name string
		args string
	}
	started := map[string]call{}
	finished := map[string]bool{}
	var usage []protocol.UsagePayload

	for i, ev := range events {
		switch ev.Type {
		case protocol.EventToolCall:
			p, ok := protocol.PayloadAs[protocol.ToolCallPayload](ev)
			if !ok {
				t.Fatalf("event %d: tool_call payload is %T", i, ev.Payload)
			}
			if p.ToolCallID == "" {
				t.Fatalf("event %d: tool_call has no tool_call_id, so it cannot be correlated", i)
			}
			if p.Name == "" {
				t.Fatalf("event %d: tool_call %s has no name; a replay cannot say what ran", i, p.ToolCallID)
			}
			// The id is the domain object that caused the event; the log's
			// audit projection navigates by it.
			if ev.CausedBy == "" {
				t.Fatalf("event %d: tool_call %s has no caused_by", i, p.ToolCallID)
			}
			if ev.CausedBy != p.ToolCallID {
				t.Fatalf("event %d: caused_by = %q, want the tool call id %q", i, ev.CausedBy, p.ToolCallID)
			}

			switch p.Status {
			case protocol.ToolCallStarted:
				started[p.ToolCallID] = call{name: p.Name, args: string(p.Args)}
			case protocol.ToolCallCompleted, protocol.ToolCallFailed:
				if _, ok := started[p.ToolCallID]; !ok {
					t.Fatalf("event %d: %s finished without a started record", i, p.ToolCallID)
				}
				finished[p.ToolCallID] = true
				if p.Status == protocol.ToolCallFailed {
					if p.Error == "" {
						t.Fatalf("event %d: failed tool call %s says nothing about why", i, p.ToolCallID)
					}
					if p.Result != "" {
						t.Fatalf("event %d: failed tool call %s also reports a result", i, p.ToolCallID)
					}
				} else if isJSONQuoted(p.Result) {
					// The exact shape of the Claude bug: content marshalled
					// back to JSON, so every replay line had quotes around it.
					t.Fatalf("event %d: result of %s is JSON-encoded (%s); a replay should show text",
						i, p.ToolCallID, p.Result)
				}
			}

		case protocol.EventUsage:
			p, ok := protocol.PayloadAs[protocol.UsagePayload](ev)
			if !ok {
				t.Fatalf("event %d: usage payload is %T", i, ev.Payload)
			}
			usage = append(usage, p)
		}
	}

	if len(started) == 0 {
		t.Fatal("a run that performed a tool call reported no tool_call event; the engine did work nobody can audit")
	}
	for id := range started {
		if !finished[id] {
			t.Fatalf("tool call %s started and never finished", id)
		}
	}

	// Usage is the budget brake's only input: a driver that drops it makes
	// `budget:` and every spend report silently wrong.
	if len(usage) == 0 {
		t.Fatal("a run reported no usage event; token accounting and `budget:` cannot work")
	}
	total := 0
	for _, u := range usage {
		total += u.InputTokens + u.OutputTokens
	}
	if total == 0 {
		t.Fatal("usage events carried no tokens")
	}
}

// isJSONQuoted reports a string that is itself a JSON string literal, which is
// what "the output was marshalled instead of read" looks like.
func isJSONQuoted(s string) bool {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return false
	}
	var out string
	return json.Unmarshal([]byte(s), &out) == nil
}
