package main

// Retention from the command line: the dry run must agree with the real run,
// and the real run must actually remove the events, not only the rows a list
// command reads.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/state"
	"github.com/lipstick-dev/lipstick/storage"
)

func seedSessions(t *testing.T, stateDir string, n int) []string {
	t.Helper()
	db, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	now := time.Now().UTC()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		id := "s-" + string(rune('a'+i))
		ts := now.Add(-time.Duration(n-i) * time.Minute)
		if err := db.Store().Sessions().Upsert(ctx, storage.SessionRecord{
			ID: id, AgentInstanceID: "a", CreatedAt: ts, UpdatedAt: ts,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.EventLog().Append(ctx, id, protocol.Event{Type: protocol.EventToolCall}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func TestStatePruneFromTheCommandLine(t *testing.T) {
	stateDir := t.TempDir()
	ids := seedSessions(t, stateDir, 4)

	out, err := runCLI(t, "state", "prune", "--keep", "1", "--dry-run", "--state", stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "would remove 3 of 4") {
		t.Fatalf("dry run = %q", out)
	}

	out, err = runCLI(t, "state", "prune", "--keep", "1", "--state", stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pruned 3 sessions, 3 events") {
		t.Fatalf("prune = %q", out)
	}

	// The surviving session still replays; the others are gone from the log too,
	// which is the half a list-only check would miss.
	db, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	if got, err := db.EventLog().Read(ctx, ids[0], 0, 0); err != nil || len(got) != 0 {
		t.Fatalf("pruned session still has events: %d (%v)", len(got), err)
	}
	if got, err := db.EventLog().Read(ctx, ids[3], 0, 0); err != nil || len(got) != 1 {
		t.Fatalf("kept session lost its events: %d (%v)", len(got), err)
	}
}

// A retention with no bound would delete everything; refusing is the only safe
// reading of "prune with no window".
func TestStatePruneRefusesAnUnboundedPolicy(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := runCLI(t, "state", "prune", "--state", stateDir); err == nil {
		t.Fatal("an unbounded prune was accepted")
	}
	if _, err := runCLI(t, "state", "prune", "--keep", "-1", "--state", stateDir); err == nil {
		t.Fatal("a negative bound was accepted")
	}
}
