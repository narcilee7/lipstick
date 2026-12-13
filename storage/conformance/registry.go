// Registry conformance: every backend that implements storage.Store runs this
// suite, so the routing/identity rules proven against mem hold for SQLite (and
// for a future Postgres) without re-litigating them per backend.
package conformance

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/storage"
)

func RunRegistrySuite(t *testing.T, newStore func() storage.Store) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("missing lookups return ErrNotFound", func(t *testing.T) {
		s := newStore()
		if _, err := s.Sessions().Get(ctx, "nope"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Sessions().Get miss = %v, want ErrNotFound", err)
		}
		if _, err := s.Identities().GetPrincipal(ctx, "nope"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("GetPrincipal miss = %v, want ErrNotFound", err)
		}
		if _, err := s.Identities().Lookup(ctx, "telegram", "nope"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Identity Lookup miss = %v, want ErrNotFound", err)
		}
		if _, err := s.Routes().Get(ctx, "nope"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Routes().Get miss = %v, want ErrNotFound", err)
		}
		if _, err := s.Routes().BySession(ctx, "nope"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Routes().BySession miss = %v, want ErrNotFound", err)
		}
	})

	t.Run("identity binding is unique per channel and user", func(t *testing.T) {
		s := newStore()
		must(t, s.Identities().Bind(ctx, storage.IdentityBinding{
			PrincipalID: "p1", Channel: "telegram", UserID: "42", CreatedAt: now,
		}))
		// Idempotent re-bind to the same principal.
		must(t, s.Identities().Bind(ctx, storage.IdentityBinding{
			PrincipalID: "p1", Channel: "telegram", UserID: "42", CreatedAt: now,
		}))
		got, err := s.Identities().Lookup(ctx, "telegram", "42")
		if err != nil {
			t.Fatal(err)
		}
		if got.PrincipalID != "p1" {
			t.Fatalf("principal = %q, want p1", got.PrincipalID)
		}

		// Rebinding moves the handle instead of duplicating it.
		must(t, s.Identities().Bind(ctx, storage.IdentityBinding{
			PrincipalID: "p2", Channel: "telegram", UserID: "42", CreatedAt: now,
		}))
		if got, _ := s.Identities().Lookup(ctx, "telegram", "42"); got.PrincipalID != "p2" {
			t.Fatalf("after rebind principal = %q, want p2", got.PrincipalID)
		}
		ids, err := s.Identities().ListByIdentity(ctx, "p1")
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) != 0 {
			t.Fatalf("p1 kept %d identities after rebind", len(ids))
		}
	})

	t.Run("one principal spans channels", func(t *testing.T) {
		s := newStore()
		for _, b := range []storage.IdentityBinding{
			{PrincipalID: "p1", Channel: "telegram", UserID: "42", CreatedAt: now},
			{PrincipalID: "p1", Channel: "feishu", UserID: "ou_9", CreatedAt: now},
			{PrincipalID: "p2", Channel: "terminal", UserID: "local", CreatedAt: now},
		} {
			must(t, s.Identities().Bind(ctx, b))
		}
		ids, err := s.Identities().ListByIdentity(ctx, "p1")
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) != 2 {
			t.Fatalf("p1 has %d identities, want 2", len(ids))
		}
		if ids[0].Channel != "feishu" || ids[1].Channel != "telegram" {
			t.Fatalf("identity order = %v", []string{ids[0].Channel, ids[1].Channel})
		}
	})

	t.Run("route upsert preserves created time", func(t *testing.T) {
		s := newStore()
		created := now.Add(-time.Hour)
		must(t, s.Routes().Put(ctx, storage.RouteRecord{
			SessionKey:  "agent::telegram:dm:42",
			Channel:     "telegram",
			SurfaceKind: "dm",
			SurfaceID:   "42",
			SessionID:   "s1",
			CreatedAt:   created,
			UpdatedAt:   created,
		}))
		must(t, s.Routes().Put(ctx, storage.RouteRecord{
			SessionKey:  "agent::telegram:dm:42",
			Channel:     "telegram",
			SurfaceKind: "dm",
			SurfaceID:   "42",
			SessionID:   "s2",
			CreatedAt:   now,
			UpdatedAt:   now,
		}))
		got, err := s.Routes().Get(ctx, "agent::telegram:dm:42")
		if err != nil {
			t.Fatal(err)
		}
		if got.SessionID != "s2" {
			t.Fatalf("session = %q, want s2", got.SessionID)
		}
		if !got.CreatedAt.Equal(created) {
			t.Fatalf("CreatedAt = %v, want preserved %v", got.CreatedAt, created)
		}
		if !got.UpdatedAt.Equal(now) {
			t.Fatalf("UpdatedAt = %v, want %v", got.UpdatedAt, now)
		}
	})

	t.Run("routes are listed per agent instance in key order", func(t *testing.T) {
		s := newStore()
		for _, r := range []storage.RouteRecord{
			{SessionKey: "a2::terminal:dm:local", AgentInstanceID: "a2", CreatedAt: now},
			{SessionKey: "a1::telegram:dm:42", AgentInstanceID: "a1", CreatedAt: now},
			{SessionKey: "a1::telegram:dm:43", AgentInstanceID: "a1", CreatedAt: now},
		} {
			must(t, s.Routes().Put(ctx, r))
		}
		got, err := s.Routes().ListByInstance(ctx, "a1")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Fatalf("a1 routes = %d, want 2", len(got))
		}
		if got[0].SessionKey != "a1::telegram:dm:42" || got[1].SessionKey != "a1::telegram:dm:43" {
			t.Fatalf("route order = %v", []string{got[0].SessionKey, got[1].SessionKey})
		}
	})

	t.Run("route resolves back from session", func(t *testing.T) {
		s := newStore()
		must(t, s.Routes().Put(ctx, storage.RouteRecord{
			SessionKey: "a1::telegram:dm:42", AgentInstanceID: "a1",
			Channel: "telegram", SurfaceKind: "dm", SurfaceID: "42", SessionID: "s1", CreatedAt: now,
		}))
		got, err := s.Routes().BySession(ctx, "s1")
		if err != nil {
			t.Fatal(err)
		}
		if got.SessionKey != "a1::telegram:dm:42" {
			t.Fatalf("session key = %q", got.SessionKey)
		}
		// Rebinding keeps the outbound direction correct.
		must(t, s.Routes().Put(ctx, storage.RouteRecord{
			SessionKey: "a1::telegram:dm:42", AgentInstanceID: "a1",
			Channel: "telegram", SurfaceKind: "dm", SurfaceID: "42", SessionID: "s2", CreatedAt: now,
		}))
		if _, err := s.Routes().BySession(ctx, "s1"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("stale session = %v, want ErrNotFound", err)
		}
	})

	t.Run("session round-trips its model preference", func(t *testing.T) {
		s := newStore()
		must(t, s.Sessions().Upsert(ctx, storage.SessionRecord{
			ID: "s1", AgentInstanceID: "a1", Name: "main::telegram:dm:42",
			Provider: "anthropic", Model: "claude-fast",
			RefDriver: "claude", RefValue: "sess_abc",
			CreatedAt: now, UpdatedAt: now,
		}))
		got, err := s.Sessions().Get(ctx, "s1")
		if err != nil {
			t.Fatal(err)
		}
		if got.Provider != "anthropic" || got.Model != "claude-fast" {
			t.Fatalf("model = %q/%q, want anthropic/claude-fast", got.Provider, got.Model)
		}
		// The resumable handle is what a daemon reopens the conversation with
		// after a restart; losing it silently starts a fresh session.
		if got.RefDriver != "claude" || got.RefValue != "sess_abc" {
			t.Fatalf("ref = %q/%q, want claude/sess_abc", got.RefDriver, got.RefValue)
		}
		// Updating the handle must not clone the session.
		must(t, s.Sessions().Upsert(ctx, storage.SessionRecord{
			ID: "s1", AgentInstanceID: "a1", Name: "main::telegram:dm:42",
			RefDriver: "claude", RefValue: "sess_def", CreatedAt: now, UpdatedAt: now,
		}))
		got, err = s.Sessions().Get(ctx, "s1")
		if err != nil {
			t.Fatal(err)
		}
		if got.RefValue != "sess_def" {
			t.Fatalf("ref after update = %q", got.RefValue)
		}
		// Empty preference means "harness default" and must survive as empty.
		must(t, s.Sessions().Upsert(ctx, storage.SessionRecord{ID: "s2", AgentInstanceID: "a1", CreatedAt: now}))
		got, err = s.Sessions().Get(ctx, "s2")
		if err != nil {
			t.Fatal(err)
		}
		if got.Provider != "" || got.Model != "" {
			t.Fatalf("default session model = %q/%q, want empty", got.Provider, got.Model)
		}
	})

	t.Run("principals round-trip", func(t *testing.T) {
		s := newStore()
		must(t, s.Identities().UpsertPrincipal(ctx, storage.PrincipalRecord{ID: "p1", DisplayName: "Alice", CreatedAt: now}))
		got, err := s.Identities().GetPrincipal(ctx, "p1")
		if err != nil {
			t.Fatal(err)
		}
		if got.DisplayName != "Alice" {
			t.Fatalf("display = %q", got.DisplayName)
		}
	})

	// The reason WithTx exists: creating a session and its route must be one
	// unit, or a failure in between leaves a session no conversation can reach.
	t.Run("transaction commits all writes", func(t *testing.T) {
		s := newStore()
		err := s.WithTx(ctx, func(tx storage.Tx) error {
			if err := tx.Sessions().Upsert(ctx, storage.SessionRecord{ID: "s1", AgentInstanceID: "a1", CreatedAt: now}); err != nil {
				return err
			}
			return tx.Routes().Put(ctx, storage.RouteRecord{
				SessionKey: "a1::telegram:dm:42", AgentInstanceID: "a1", SessionID: "s1", CreatedAt: now,
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Sessions().Get(ctx, "s1"); err != nil {
			t.Fatalf("session not committed: %v", err)
		}
		if _, err := s.Routes().Get(ctx, "a1::telegram:dm:42"); err != nil {
			t.Fatalf("route not committed: %v", err)
		}
	})

	t.Run("transaction rolls back on error", func(t *testing.T) {
		s := newStore()
		sentinel := errors.New("boom")
		err := s.WithTx(ctx, func(tx storage.Tx) error {
			if err := tx.Sessions().Upsert(ctx, storage.SessionRecord{ID: "s1", AgentInstanceID: "a1", CreatedAt: now}); err != nil {
				return err
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("WithTx error = %v, want the callback's error", err)
		}
		if _, err := s.Sessions().Get(ctx, "s1"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("rolled-back session is visible: %v", err)
		}
	})

	t.Run("reads inside a transaction see its writes", func(t *testing.T) {
		s := newStore()
		err := s.WithTx(ctx, func(tx storage.Tx) error {
			if err := tx.Sessions().Upsert(ctx, storage.SessionRecord{ID: "s1", AgentInstanceID: "a1", CreatedAt: now}); err != nil {
				return err
			}
			_, err := tx.Sessions().Get(ctx, "s1")
			return err
		})
		if err != nil {
			t.Fatalf("read-after-write in tx: %v", err)
		}
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// RunSessionRetentionSuite covers the two methods retention needs. They are in
// the shared suite for the usual reason: a backend that lists in a different
// order, or deletes a session the other one keeps, would make `state prune`
// behave differently per installation.
func RunSessionRetentionSuite(t *testing.T, newStore func() storage.Store) {
	t.Helper()
	ctx := context.Background()
	base := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	seed := func(s storage.Store) {
		for i, age := range []time.Duration{0, time.Hour, 2 * time.Hour} {
			id := fmt.Sprintf("s-%d", i)
			if err := s.Sessions().Upsert(ctx, storage.SessionRecord{
				ID:              id,
				AgentInstanceID: "agent",
				Model:           "m",
				CreatedAt:       base.Add(-age),
				UpdatedAt:       base.Add(-age),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Run("lists newest first", func(t *testing.T) {
		s := newStore()
		seed(s)
		list, err := s.Sessions().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 3 {
			t.Fatalf("List returned %d sessions", len(list))
		}
		for i := 1; i < len(list); i++ {
			if list[i].CreatedAt.After(list[i-1].CreatedAt) {
				t.Fatalf("List is not newest-first: %v", []string{list[0].ID, list[1].ID, list[2].ID})
			}
		}
	})

	t.Run("deletes one session and reports a miss afterwards", func(t *testing.T) {
		s := newStore()
		seed(s)
		if err := s.Sessions().Delete(ctx, "s-1"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Sessions().Get(ctx, "s-1"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Get after delete = %v, want ErrNotFound", err)
		}
		if err := s.Sessions().Delete(ctx, "s-1"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("second delete = %v, want ErrNotFound (retention must be able to tell a miss from a failure)", err)
		}
		list, err := s.Sessions().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 2 {
			t.Fatalf("List = %d sessions, want 2", len(list))
		}
	})
}
