// Registry conformance: every backend that implements storage.RegistryStore
// runs this suite, so the routing/identity rules proven against mem hold for
// SQLite and Postgres without re-litigating them per backend.
package conformance

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/storage"
)

func RunRegistrySuite(t *testing.T, newStore func() storage.RegistryStore) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("missing lookups return ErrNotFound", func(t *testing.T) {
		s := newStore()
		if _, err := s.GetSession(ctx, "nope"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("GetSession miss = %v, want ErrNotFound", err)
		}
		if _, err := s.GetPrincipal(ctx, "nope"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("GetPrincipal miss = %v, want ErrNotFound", err)
		}
		if _, err := s.LookupIdentity(ctx, "telegram", "nope"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("LookupIdentity miss = %v, want ErrNotFound", err)
		}
		if _, err := s.GetRoute(ctx, "nope"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("GetRoute miss = %v, want ErrNotFound", err)
		}
		if _, err := s.FindRouteBySession(ctx, "nope"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("FindRouteBySession miss = %v, want ErrNotFound", err)
		}
	})

	t.Run("identity binding is unique per channel and user", func(t *testing.T) {
		s := newStore()
		must(t, s.BindIdentity(ctx, storage.IdentityBinding{
			PrincipalID: "p1", Channel: "telegram", UserID: "42", CreatedAt: now,
		}))
		// Re-binding the same handle to the same principal is idempotent.
		must(t, s.BindIdentity(ctx, storage.IdentityBinding{
			PrincipalID: "p1", Channel: "telegram", UserID: "42", CreatedAt: now,
		}))
		got, err := s.LookupIdentity(ctx, "telegram", "42")
		if err != nil {
			t.Fatal(err)
		}
		if got.PrincipalID != "p1" {
			t.Fatalf("principal = %q, want p1", got.PrincipalID)
		}

		// Rebinding the handle moves it, it does not duplicate it.
		must(t, s.BindIdentity(ctx, storage.IdentityBinding{
			PrincipalID: "p2", Channel: "telegram", UserID: "42", CreatedAt: now,
		}))
		if got, _ := s.LookupIdentity(ctx, "telegram", "42"); got.PrincipalID != "p2" {
			t.Fatalf("after rebind principal = %q, want p2", got.PrincipalID)
		}
		ids, err := s.ListIdentities(ctx, "p1")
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
			must(t, s.BindIdentity(ctx, b))
		}
		ids, err := s.ListIdentities(ctx, "p1")
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) != 2 {
			t.Fatalf("p1 has %d identities, want 2", len(ids))
		}
		// ListIdentities is deterministic: ordered by channel then user.
		if ids[0].Channel != "feishu" || ids[1].Channel != "telegram" {
			t.Fatalf("identity order = %v", []string{ids[0].Channel, ids[1].Channel})
		}
	})

	t.Run("route upsert preserves created time", func(t *testing.T) {
		s := newStore()
		created := now.Add(-time.Hour)
		must(t, s.PutRoute(ctx, storage.RouteRecord{
			SessionKey:  "agent::telegram:dm:42",
			Channel:     "telegram",
			SurfaceKind: "dm",
			SurfaceID:   "42",
			SessionID:   "s1",
			CreatedAt:   created,
			UpdatedAt:   created,
		}))
		// A rebound session updates the route in place.
		must(t, s.PutRoute(ctx, storage.RouteRecord{
			SessionKey:  "agent::telegram:dm:42",
			Channel:     "telegram",
			SurfaceKind: "dm",
			SurfaceID:   "42",
			SessionID:   "s2",
			CreatedAt:   now,
			UpdatedAt:   now,
		}))
		got, err := s.GetRoute(ctx, "agent::telegram:dm:42")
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
			must(t, s.PutRoute(ctx, r))
		}
		got, err := s.ListRoutes(ctx, "a1")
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
		must(t, s.PutRoute(ctx, storage.RouteRecord{
			SessionKey: "a1::telegram:dm:42", AgentInstanceID: "a1",
			Channel: "telegram", SurfaceKind: "dm", SurfaceID: "42", SessionID: "s1", CreatedAt: now,
		}))
		got, err := s.FindRouteBySession(ctx, "s1")
		if err != nil {
			t.Fatal(err)
		}
		if got.SessionKey != "a1::telegram:dm:42" {
			t.Fatalf("session key = %q", got.SessionKey)
		}
		// Rebinding keeps the outbound direction correct.
		must(t, s.PutRoute(ctx, storage.RouteRecord{
			SessionKey: "a1::telegram:dm:42", AgentInstanceID: "a1",
			Channel: "telegram", SurfaceKind: "dm", SurfaceID: "42", SessionID: "s2", CreatedAt: now,
		}))
		if _, err := s.FindRouteBySession(ctx, "s1"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("stale session = %v, want ErrNotFound", err)
		}
	})

	t.Run("session round-trips its model preference", func(t *testing.T) {
		s := newStore()
		must(t, s.UpsertSession(ctx, storage.SessionRecord{
			ID: "s1", AgentInstanceID: "a1", Name: "main::telegram:dm:42",
			Provider: "anthropic", Model: "claude-fast",
			CreatedAt: now, UpdatedAt: now,
		}))
		got, err := s.GetSession(ctx, "s1")
		if err != nil {
			t.Fatal(err)
		}
		if got.Provider != "anthropic" || got.Model != "claude-fast" {
			t.Fatalf("model = %q/%q, want anthropic/claude-fast", got.Provider, got.Model)
		}
		// Empty preference means "harness default" and must survive as empty.
		must(t, s.UpsertSession(ctx, storage.SessionRecord{ID: "s2", AgentInstanceID: "a1", CreatedAt: now}))
		got, err = s.GetSession(ctx, "s2")
		if err != nil {
			t.Fatal(err)
		}
		if got.Provider != "" || got.Model != "" {
			t.Fatalf("default session model = %q/%q, want empty", got.Provider, got.Model)
		}
	})

	t.Run("principals round-trip", func(t *testing.T) {
		s := newStore()
		must(t, s.UpsertPrincipal(ctx, storage.PrincipalRecord{ID: "p1", DisplayName: "Alice", CreatedAt: now}))
		got, err := s.GetPrincipal(ctx, "p1")
		if err != nil {
			t.Fatal(err)
		}
		if got.DisplayName != "Alice" {
			t.Fatalf("display = %q", got.DisplayName)
		}
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
