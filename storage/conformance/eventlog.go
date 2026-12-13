// Package conformance holds shared behavior suites that every storage
// backend must pass (see ADR-0001). sqlite/postgres implementations run
// the same suites as mem.
package conformance

import (
	"context"
	"testing"

	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage"
)

func durable(t protocol.EventType) protocol.Event {
	return protocol.Event{Type: t, Payload: protocol.TextDeltaPayload{Delta: "x"}}
}

// mustAppend appends a durable event and fails the test on error. Setup
// steps in a suite have no meaningful recovery, so abort loudly.
func mustAppend(t *testing.T, log storage.EventLog, sessionID string, ev protocol.Event) int64 {
	t.Helper()
	seq, err := log.Append(context.Background(), sessionID, ev)
	if err != nil {
		t.Fatalf("append %s: %v", ev.Type, err)
	}
	return seq
}

func RunEventLogSuite(t *testing.T, newLog func() storage.EventLog) {
	t.Helper()
	ctx := context.Background()

	t.Run("assigns monotonic seq to durable events", func(t *testing.T) {
		log := newLog()
		for want := int64(1); want <= 3; want++ {
			got, err := log.Append(ctx, "s1", durable(protocol.EventToolCall))
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("seq = %d, want %d", got, want)
			}
		}
	})

	t.Run("ephemeral events do not consume seq", func(t *testing.T) {
		log := newLog()
		if _, err := log.Append(ctx, "s1", durable(protocol.EventToolCall)); err != nil {
			t.Fatal(err)
		}
		seq, err := log.Append(ctx, "s1", protocol.Event{Type: protocol.EventTextDelta})
		if err != nil {
			t.Fatal(err)
		}
		if seq != 0 {
			t.Fatalf("ephemeral seq = %d, want 0", seq)
		}
		got, err := log.Append(ctx, "s1", durable(protocol.EventToolCall))
		if err != nil {
			t.Fatal(err)
		}
		if got != 2 {
			t.Fatalf("next durable seq = %d, want 2", got)
		}
	})

	t.Run("sessions are independent streams", func(t *testing.T) {
		log := newLog()
		mustAppend(t, log, "s1", durable(protocol.EventToolCall))
		mustAppend(t, log, "s2", durable(protocol.EventToolCall))
		got, err := log.Append(ctx, "s1", durable(protocol.EventToolCall))
		if err != nil {
			t.Fatal(err)
		}
		if got != 2 {
			t.Fatalf("s1 seq = %d, want 2", got)
		}
	})

	t.Run("turn metadata round-trips", func(t *testing.T) {
		log := newLog()
		ev := durable(protocol.EventToolCall)
		ev.TurnID = "turn-1"
		ev.Step = 3
		ev.CausedBy = "call-9"
		mustAppend(t, log, "s1", ev)

		events, err := log.Read(ctx, "s1", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 {
			t.Fatalf("events = %d", len(events))
		}
		got := events[0]
		if got.TurnID != "turn-1" || got.Step != 3 || got.CausedBy != "call-9" {
			t.Fatalf("metadata = turn %q step %d cause %q", got.TurnID, got.Step, got.CausedBy)
		}
	})

	t.Run("read is ordered from cursor", func(t *testing.T) {
		log := newLog()
		for i := 0; i < 5; i++ {
			mustAppend(t, log, "s1", durable(protocol.EventUsage))
		}
		events, err := log.Read(ctx, "s1", 2, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 3 || *events[0].Seq != 3 || *events[2].Seq != 5 {
			t.Fatalf("read returned %d events, first seq %v", len(events), events[0].Seq)
		}
		limited, err := log.Read(ctx, "s1", 0, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(limited) != 2 {
			t.Fatalf("limited read returned %d events, want 2", len(limited))
		}
	})

	t.Run("latest tracks assigned seq", func(t *testing.T) {
		log := newLog()
		mustAppend(t, log, "s1", durable(protocol.EventToolCall))
		mustAppend(t, log, "s1", protocol.Event{Type: protocol.EventTextDelta})
		mustAppend(t, log, "s1", durable(protocol.EventToolCall))
		latest, err := log.Latest(ctx, "s1")
		if err != nil {
			t.Fatal(err)
		}
		if latest != 2 {
			t.Fatalf("latest = %d, want 2", latest)
		}
	})
}

// DeleteSession is what retention is built on, so it is asserted the same way
// every other guarantee is: both backends, one suite. The interesting part is
// not "the rows are gone" but "a deleted session looks new again", because that
// is what lets a pruned id be reused without replay seeing ghosts.
func RunEventLogDeleteSuite(t *testing.T, newLog func() storage.EventLog) {
	t.Helper()
	ctx := context.Background()

	t.Run("delete removes every event of one session only", func(t *testing.T) {
		log := newLog()
		for i := 0; i < 3; i++ {
			if _, err := log.Append(ctx, "keep", durable(protocol.EventToolCall)); err != nil {
				t.Fatal(err)
			}
			if _, err := log.Append(ctx, "drop", durable(protocol.EventToolCall)); err != nil {
				t.Fatal(err)
			}
		}
		n, err := log.DeleteSession(ctx, "drop")
		if err != nil {
			t.Fatal(err)
		}
		if n != 3 {
			t.Fatalf("deleted %d events, want 3", n)
		}
		if got, err := log.Read(ctx, "drop", 0, 0); err != nil || len(got) != 0 {
			t.Fatalf("deleted session still reads %d events (err %v)", len(got), err)
		}
		if got, err := log.Read(ctx, "keep", 0, 0); err != nil || len(got) != 3 {
			t.Fatalf("other session lost events: %d (err %v)", len(got), err)
		}
	})

	t.Run("a deleted session starts over", func(t *testing.T) {
		log := newLog()
		if _, err := log.Append(ctx, "s", durable(protocol.EventToolCall)); err != nil {
			t.Fatal(err)
		}
		if _, err := log.DeleteSession(ctx, "s"); err != nil {
			t.Fatal(err)
		}
		if got, err := log.Latest(ctx, "s"); err != nil || got != 0 {
			t.Fatalf("Latest after delete = %d (err %v), want 0", got, err)
		}
		seq, err := log.Append(ctx, "s", durable(protocol.EventToolCall))
		if err != nil {
			t.Fatal(err)
		}
		if seq != 1 {
			t.Fatalf("first append after delete = %d, want 1", seq)
		}
	})

	t.Run("deleting an unknown session is not an error", func(t *testing.T) {
		log := newLog()
		n, err := log.DeleteSession(ctx, "never-existed")
		if err != nil || n != 0 {
			t.Fatalf("n=%d err=%v, want 0 and no error (retention retries are harmless)", n, err)
		}
	})
}
