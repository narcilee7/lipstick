package state

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/sqlite"
)

// openTestDB builds a real state directory: retention deletes rows, and a fake
// backend would let the test pass while the SQL was wrong.
func openTestDB(t *testing.T) *sqlite.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seed(t *testing.T, db *sqlite.DB, now time.Time, n int) []string {
	t.Helper()
	ctx := context.Background()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		id := "s-" + string(rune('a'+i))
		ts := now.Add(-time.Duration(n-i) * time.Hour)
		if err := db.Store().Sessions().Upsert(ctx, storage.SessionRecord{
			ID: id, AgentInstanceID: "agent", CreatedAt: ts, UpdatedAt: ts,
		}); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 3; j++ {
			if _, err := db.EventLog().Append(ctx, id, protocol.Event{Type: protocol.EventToolCall}); err != nil {
				t.Fatal(err)
			}
		}
		ids = append(ids, id)
	}
	return ids
}

func TestPruneKeepsTheNewestSessionsAndTheirEvents(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().UTC()
	ids := seed(t, db, now, 5)

	res, err := Prune(context.Background(), db, Retention{KeepSessions: 2}, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Sessions != 3 || res.Events != 9 {
		t.Fatalf("pruned %d sessions / %d events, want 3 / 9", res.Sessions, res.Events)
	}

	list, err := db.Store().Sessions().List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != ids[4] || list[1].ID != ids[3] {
		t.Fatalf("kept %v, want the two newest (%s, %s)", list, ids[4], ids[3])
	}
	// The survivors must still replay.
	kept, err := db.EventLog().Read(context.Background(), ids[4], 0, 0)
	if err != nil || len(kept) != 3 {
		t.Fatalf("newest session has %d events (err %v), want 3", len(kept), err)
	}
	gone, err := db.EventLog().Read(context.Background(), ids[0], 0, 0)
	if err != nil || len(gone) != 0 {
		t.Fatalf("pruned session still replays %d events (err %v)", len(gone), err)
	}
}

// The age bound is independent: a session can be inside the count and still be
// too old to be worth keeping.
func TestPruneDropsSessionsOlderThanTheWindow(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().UTC()
	ids := seed(t, db, now, 3) // 3h, 2h, 1h ago

	res, err := Prune(context.Background(), db, Retention{OlderThan: 90 * time.Minute}, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Sessions != 2 {
		t.Fatalf("pruned %d sessions, want 2 (only the 1h-old one stays)", res.Sessions)
	}
	if _, err := db.Store().Sessions().Get(context.Background(), ids[2]); err != nil {
		t.Fatalf("the recent session was deleted: %v", err)
	}
}

func TestPruneRefusesAnEmptyPolicy(t *testing.T) {
	db := openTestDB(t)
	seed(t, db, time.Now(), 1)
	if _, err := Prune(context.Background(), db, Retention{}, time.Now()); err == nil {
		t.Fatal("an empty retention pruned nothing and said nothing; it must refuse")
	}
	if _, err := Prune(context.Background(), db, Retention{KeepSessions: -1}, time.Now()); err == nil {
		t.Fatal("negative retention accepted")
	}
}

// Deleting rows does not shrink a SQLite file, which is why vacuum is its own
// step: after a prune, the file should get smaller (or at least not grow).
func TestVacuumShrinksAfterPrune(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	now := time.Now().UTC()
	// Enough payload to matter: the vacuum below is measured, not assumed.
	blob := make([]byte, 8<<10)
	for i := range blob {
		blob[i] = 'x'
	}
	for i := 0; i < 60; i++ {
		id := "s-" + string(rune('A'+i))
		ts := now.Add(-time.Duration(i) * time.Hour)
		if err := db.Store().Sessions().Upsert(ctx, storage.SessionRecord{ID: id, CreatedAt: ts, UpdatedAt: ts}); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 5; j++ {
			if _, err := db.EventLog().Append(ctx, id, protocol.Event{
				Type:    protocol.EventToolCall,
				Payload: protocol.ToolCallPayload{ToolCallID: id, Name: "bash", Result: string(blob)},
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The WAL is part of the footprint. Measuring only the main file measures
	// whatever the writer happened to flush.
	size := func() int64 {
		var total int64
		for _, name := range []string{DBPath(dir), DBPath(dir) + "-wal"} {
			info, err := os.Stat(name)
			if err != nil {
				continue
			}
			total += info.Size()
		}
		return total
	}
	before := size()

	if _, err := Prune(ctx, db, Retention{KeepSessions: 5}, now); err != nil {
		t.Fatal(err)
	}
	if err := db.Vacuum(ctx); err != nil {
		t.Fatal(err)
	}
	after := size()
	if after >= before {
		t.Fatalf("vacuum did not reclaim space: %d -> %d bytes", before, after)
	}
}

// Dry-run and a real run must agree: two implementations of one rule is how a
// preview starts lying about what it is about to delete.
func TestPreviewMatchesWhatPruneDoes(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().UTC()
	seed(t, db, now, 6)
	for _, ret := range []Retention{{KeepSessions: 2}, {OlderThan: 90 * time.Minute}, {KeepSessions: 4, OlderThan: 90 * time.Minute}} {
		// Re-read each round: the previous prune changed what is left, and a
		// preview computed from a stale list is exactly the disagreement this
		// test exists to catch.
		sessions, err := db.Store().Sessions().List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		would := ret.Preview(sessions, now)
		res, err := Prune(context.Background(), db, ret, now)
		if err != nil {
			t.Fatal(err)
		}
		if would != res.Sessions {
			t.Fatalf("retention %+v: preview said %d, prune removed %d", ret, would, res.Sessions)
		}
	}
}
