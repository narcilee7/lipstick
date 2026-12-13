package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/conformance"
	"github.com/lipstick-dev/lipstick/storage/sqlite"
)

// openDB gives each subtest its own database file in a temp dir, so suites that
// assume a clean store stay honest.
func openDB(t testing.TB) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "lipstick.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestEventLog(t *testing.T) {
	newLog := func() storage.EventLog { return openDB(t).EventLog() }
	conformance.RunEventLogSuite(t, newLog)
	conformance.RunEventLogDeleteSuite(t, newLog)
}

func TestRegistry(t *testing.T) {
	conformance.RunRegistrySuite(t, func() storage.Store {
		return openDB(t).Store()
	})

	conformance.RunSessionRetentionSuite(t, func() storage.Store {
		return openDB(t).Store()
	})
}

func TestBlobs(t *testing.T) {
	conformance.RunBlobSuite(t, func() storage.BlobStore {
		return openDB(t).Blobs()
	})
}

func TestCredentials(t *testing.T) {
	conformance.RunCredentialSuite(t, func(testing.TB) storage.CredentialStore {
		return openDB(t).Credentials()
	})
}

// Durability is the whole point of this backend: a reopened database must serve
// the same events, with payloads decoded back into their canonical types.
func TestEventsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lipstick.db")
	ctx := context.Background()

	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.EventLog().Append(ctx, "s1", protocol.Event{
		Type: protocol.EventApprovalRequest,
		Payload: protocol.ApprovalRequestPayload{
			ApprovalID: "ap-1", Kind: protocol.ApprovalCommandExecution, Title: "rm -rf dist",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.EventLog().Append(ctx, "s1", protocol.Event{
		Type:    protocol.EventTurnCompleted,
		Payload: protocol.TurnCompletedPayload{StopReason: "stop"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()

	events, err := reopened.EventLog().Read(ctx, "s1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("read %d events after reopen, want 2", len(events))
	}
	req, ok := events[0].Payload.(*protocol.ApprovalRequestPayload)
	if !ok {
		t.Fatalf("payload type after reopen = %T, want *ApprovalRequestPayload", events[0].Payload)
	}
	if req.ApprovalID != "ap-1" || req.Kind != protocol.ApprovalCommandExecution {
		t.Fatalf("payload = %+v", req)
	}
	if events[0].Seq == nil || *events[0].Seq != 1 {
		t.Fatalf("seq = %v", events[0].Seq)
	}
}

// Two goroutines appending to the same session must never produce a duplicate
// or skipped sequence number, otherwise replay has silent holes.
func TestConcurrentAppendsAreSerialized(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()

	const writers, perWriter = 8, 25
	var wg sync.WaitGroup
	errs := make(chan error, writers*perWriter)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				if _, err := db.EventLog().Append(ctx, "s1", protocol.Event{
					Type:    protocol.EventUsage,
					Payload: protocol.UsagePayload{InputTokens: 1},
				}); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("append: %v", err)
	}

	events, err := db.EventLog().Read(ctx, "s1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != writers*perWriter {
		t.Fatalf("got %d events, want %d", len(events), writers*perWriter)
	}
	for i, ev := range events {
		if ev.Seq == nil || *ev.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %v, want %d", i, ev.Seq, i+1)
		}
	}
}

func TestEphemeralEventsAreNotPersisted(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seq, err := db.EventLog().Append(ctx, "s1", protocol.Event{
		Type:    protocol.EventTextDelta,
		Payload: protocol.TextDeltaPayload{Delta: "hi"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seq != 0 {
		t.Fatalf("ephemeral seq = %d, want 0", seq)
	}
	events, err := db.EventLog().Read(ctx, "s1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("ephemeral event was persisted: %+v", events)
	}
}

func TestOpenRequiresPath(t *testing.T) {
	if _, err := sqlite.Open(""); err == nil {
		t.Fatal("empty path accepted")
	}
}

func TestReopenAfterClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lipstick.db")
	first, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := sqlite.Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = second.Close() }()
	if _, err := second.Store().Sessions().Get(context.Background(), "nope"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("miss = %v, want ErrNotFound", err)
	}
}
