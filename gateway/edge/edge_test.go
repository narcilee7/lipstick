package edge_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/gateway/edge"
	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/mem"
)

type fixture struct {
	guard    *edge.Guard
	registry *mem.Store
	audits   []edge.AuditEntry
	requests []edge.PairingRequest

	now   time.Time
	codes []string
	clock func() time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		registry: mem.NewStore(),
		now:      time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC),
		codes:    []string{"111111", "222222", "333333"},
	}
	f.clock = func() time.Time { return f.now }
	f.guard = edge.New(edge.Config{
		Registry:       f.registry,
		OwnerPrincipal: "owner",
		Now:            f.clock,
		NewCode: func() (string, error) {
			if len(f.codes) == 0 {
				return "999999", nil
			}
			c := f.codes[0]
			f.codes = f.codes[1:]
			return c, nil
		},
		Auditor: edge.AuditorFunc(func(_ context.Context, e edge.AuditEntry) {
			f.audits = append(f.audits, e)
		}),
		Notifier: edge.PairingNotifierFunc(func(_ context.Context, r edge.PairingRequest) error {
			f.requests = append(f.requests, r)
			return nil
		}),
	})
	t.Cleanup(func() {})
	return f
}

func TestUnknownIdentityTriggersOnePairingRequest(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	_, err := f.guard.Authenticate(ctx, "telegram", "42")
	if !errors.Is(err, edge.ErrPairingRequired) {
		t.Fatalf("first contact = %v, want ErrPairingRequired", err)
	}
	// Repeated messages must not spam the owner with new codes.
	if _, err := f.guard.Authenticate(ctx, "telegram", "42"); !errors.Is(err, edge.ErrPairingRequired) {
		t.Fatalf("second contact = %v, want ErrPairingRequired", err)
	}
	if len(f.requests) != 2 {
		t.Fatalf("notifier called %d times", len(f.requests))
	}
	if f.requests[0].Code != f.requests[1].Code {
		t.Fatalf("codes differ: %q vs %q", f.requests[0].Code, f.requests[1].Code)
	}
	if len(f.guard.PendingPairings()) != 1 {
		t.Fatalf("pending = %d, want 1", len(f.guard.PendingPairings()))
	}
}

func TestApproveBindsIdentityThenAuthenticates(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	_, err := f.guard.Authenticate(ctx, "telegram", "42")
	if !errors.Is(err, edge.ErrPairingRequired) {
		t.Fatalf("want pairing required, got %v", err)
	}
	binding, err := f.guard.ApprovePairing(ctx, "111111")
	if err != nil {
		t.Fatal(err)
	}
	if binding.PrincipalID != "owner" || binding.UserID != "42" {
		t.Fatalf("binding = %+v", binding)
	}

	p, err := f.guard.Authenticate(ctx, "telegram", "42")
	if err != nil {
		t.Fatalf("authenticate after pairing: %v", err)
	}
	if p.ID != "owner" {
		t.Fatalf("principal = %q, want owner", p.ID)
	}

	// The code is single-use.
	if _, err := f.guard.ApprovePairing(ctx, "111111"); !errors.Is(err, edge.ErrPairingInvalid) {
		t.Fatalf("reused code = %v, want ErrPairingInvalid", err)
	}
}

func TestDenyLeavesIdentityUnknown(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if _, err := f.guard.Authenticate(ctx, "feishu", "ou_1"); !errors.Is(err, edge.ErrPairingRequired) {
		t.Fatalf("want pairing required, got %v", err)
	}
	if err := f.guard.DenyPairing(ctx, "111111"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.guard.Authenticate(ctx, "feishu", "ou_1"); !errors.Is(err, edge.ErrPairingRequired) {
		t.Fatalf("after deny = %v, want ErrPairingRequired", err)
	}
	if len(f.requests) != 2 {
		t.Fatalf("notifications = %d, want 2 (one per contact)", len(f.requests))
	}
}

func TestExpiredCodeIsRejected(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if _, err := f.guard.Authenticate(ctx, "telegram", "42"); !errors.Is(err, edge.ErrPairingRequired) {
		t.Fatalf("want pairing required, got %v", err)
	}
	f.now = f.now.Add(11 * time.Minute)
	if _, err := f.guard.ApprovePairing(ctx, "111111"); !errors.Is(err, edge.ErrPairingInvalid) {
		t.Fatalf("expired code = %v, want ErrPairingInvalid", err)
	}
	if n := f.guard.Expire(); n != 0 {
		t.Fatalf("expire dropped %d, want 0 (already dropped on use)", n)
	}
}

func TestExpireSweepsStaleRequests(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.guard.Authenticate(ctx, "telegram", "42"); !errors.Is(err, edge.ErrPairingRequired) {
		t.Fatalf("want pairing required, got %v", err)
	}
	f.now = f.now.Add(11 * time.Minute)
	if n := f.guard.Expire(); n != 1 {
		t.Fatalf("expire dropped %d, want 1", n)
	}
	if len(f.guard.PendingPairings()) != 0 {
		t.Fatal("expired request still pending")
	}
}

func TestAllowlistDeniesPairedPrincipal(t *testing.T) {
	f := newFixture(t)
	// Rebuild with an allowlist that excludes the owner.
	f.guard = edge.New(edge.Config{
		Registry:          f.registry,
		OwnerPrincipal:    "owner",
		AllowedPrincipals: []string{"someone-else"},
		Now:               f.clock,
	})
	ctx := context.Background()

	// Seed a paired identity directly: the deny path is what is under test.
	now := f.now
	if err := f.registry.Identities().UpsertPrincipal(ctx, storage.PrincipalRecord{ID: "owner", DisplayName: "owner", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := f.registry.Identities().Bind(ctx, storage.IdentityBinding{PrincipalID: "owner", Channel: "telegram", UserID: "42", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}

	_, err := f.guard.Authenticate(ctx, "telegram", "42")
	if !errors.Is(err, edge.ErrForbidden) {
		t.Fatalf("allowlist miss = %v, want ErrForbidden", err)
	}
}

func TestPairingDisabledDeniesEveryone(t *testing.T) {
	f := newFixture(t)
	f.guard = edge.New(edge.Config{Registry: f.registry, Now: f.clock})
	if _, err := f.guard.Authenticate(context.Background(), "telegram", "42"); !errors.Is(err, edge.ErrForbidden) {
		t.Fatalf("no owner configured = %v, want ErrForbidden", err)
	}
}

func TestWrongCodeCountsAndDoesNotConsume(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.guard.Authenticate(ctx, "telegram", "42"); !errors.Is(err, edge.ErrPairingRequired) {
		t.Fatalf("want pairing required, got %v", err)
	}
	for _, bad := range []string{"000000", "abc"} {
		if _, err := f.guard.ApprovePairing(ctx, bad); !errors.Is(err, edge.ErrPairingInvalid) {
			t.Fatalf("wrong code %q = %v, want ErrPairingInvalid", bad, err)
		}
	}
	// A wrong guess must not burn the legitimate code.
	if _, err := f.guard.ApprovePairing(ctx, "111111"); err != nil {
		t.Fatalf("correct code after wrong guesses: %v", err)
	}
}

func TestParsePairingCommand(t *testing.T) {
	for _, tc := range []struct {
		text string
		verb string
		code string
		ok   bool
	}{
		{"pair 123456", "pair", "123456", true},
		{"APPROVE 123456", "pair", "123456", true},
		{"deny 123456", "deny", "123456", true},
		{"hello", "", "", false},
		{"pair", "", "", false},
		{"pair 1 2", "", "", false},
	} {
		verb, code, ok := edge.ParsePairingCommand(tc.text)
		if verb != tc.verb || code != tc.code || ok != tc.ok {
			t.Fatalf("parse %q = (%q,%q,%v), want (%q,%q,%v)", tc.text, verb, code, ok, tc.verb, tc.code, tc.ok)
		}
	}
}

func TestAuditRecordsDecisions(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.guard.Authenticate(ctx, "telegram", "42"); !errors.Is(err, edge.ErrPairingRequired) {
		t.Fatalf("want pairing required, got %v", err)
	}
	if len(f.audits) == 0 {
		t.Fatal("no audit entries")
	}
	last := f.audits[len(f.audits)-1]
	if last.Kind != edge.KindAuthn || last.Outcome != "pending" || last.Channel != "telegram" {
		t.Fatalf("audit = %+v", last)
	}
}

func TestEventLogAuditorAppendsDurableEvents(t *testing.T) {
	log := mem.NewEventLog()
	auditor := edge.NewEventLogAuditor(log, "gateway")
	auditor.Record(context.Background(), edge.AuditEntry{Kind: edge.KindInbound, Principal: "p1", Outcome: "ok"})
	events, err := log.Read(context.Background(), "gateway", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Type != "audit" {
		t.Fatalf("events = %+v", events)
	}
}
