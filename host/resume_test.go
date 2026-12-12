package host

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/mem"
)

// resumableProvider records whether a session was reopened or created. The
// engine side is irrelevant to this test: what matters is that the host
// persists the driver handle and uses it on the next open.
type resumableProvider struct {
	mu          sync.Mutex
	created     int
	resumed     []harness.SessionRef
	resumeErr   error
	refPrefix   string
	nextSession int
}

func (p *resumableProvider) Info() harness.ProviderInfo {
	return harness.ProviderInfo{Name: "resumable"}
}

func (p *resumableProvider) Start(context.Context, harness.RuntimeSpec) (harness.Runtime, error) {
	return &resumableRuntime{p: p}, nil
}

type resumableRuntime struct{ p *resumableProvider }

func (r *resumableRuntime) Capabilities() harness.CapabilitySet {
	return harness.CapabilitySet{Streaming: true, SessionResume: true}
}

func (r *resumableRuntime) NewSession(_ context.Context, spec harness.SessionSpec) (harness.BoundSession, error) {
	r.p.mu.Lock()
	defer r.p.mu.Unlock()
	r.p.created++
	r.p.nextSession++
	return &resumableSession{ref: harness.SessionRef{Driver: "resumable", Value: r.p.refPrefix + spec.ID}}, nil
}

func (r *resumableRuntime) Resume(_ context.Context, ref harness.SessionRef) (harness.BoundSession, error) {
	r.p.mu.Lock()
	defer r.p.mu.Unlock()
	r.p.resumed = append(r.p.resumed, ref)
	if r.p.resumeErr != nil {
		return nil, r.p.resumeErr
	}
	return &resumableSession{ref: ref}, nil
}

func (r *resumableRuntime) Close(context.Context) error { return nil }

type resumableSession struct{ ref harness.SessionRef }

func (s *resumableSession) Ref() harness.SessionRef { return s.ref }

func (s *resumableSession) Run(context.Context, protocol.Input) (harness.RunHandle, error) {
	return emptyRun(), nil
}

func (s *resumableSession) Close(context.Context) error { return nil }

func emptyRun() harness.RunHandle {
	h := &emptyHandle{events: make(chan protocol.Event), done: make(chan struct{})}
	close(h.events)
	close(h.done)
	return h
}

type emptyHandle struct {
	events chan protocol.Event
	done   chan struct{}
}

func (h *emptyHandle) Events() <-chan protocol.Event    { return h.events }
func (h *emptyHandle) Wait() (harness.RunResult, error) { <-h.done; return harness.RunResult{}, nil }
func (h *emptyHandle) Cancel(context.Context) error     { return nil }

func openHost(t *testing.T, store storage.Store, p harness.Provider) *Host {
	t.Helper()
	h, err := New(Config{Provider: p, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return h
}

// A daemon restart must reopen the engine session, not start a new conversation
// under an old identity.
func TestOpenSessionResumesPersistedRef(t *testing.T) {
	ctx := context.Background()
	store := mem.NewStore()
	p := &resumableProvider{refPrefix: "fresh-"}

	first := openHost(t, store, p)
	if _, err := first.OpenSession(ctx, SessionOptions{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	rec, err := store.Sessions().Get(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.RefDriver != "resumable" || rec.RefValue != "fresh-s1" {
		t.Fatalf("stored ref = %q/%q", rec.RefDriver, rec.RefValue)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}

	second := openHost(t, store, p)
	defer func() { _ = second.Close(ctx) }()
	if _, err := second.OpenSession(ctx, SessionOptions{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if len(p.resumed) != 1 || p.resumed[0].Value != "fresh-s1" {
		t.Fatalf("resumed = %+v", p.resumed)
	}
	if p.created != 1 {
		t.Fatalf("created %d sessions, want 1 (the second open must resume)", p.created)
	}

	// A new id still creates a fresh engine session.
	if _, err := second.OpenSession(ctx, SessionOptions{ID: "s2"}); err != nil {
		t.Fatal(err)
	}
	if p.created != 2 {
		t.Fatalf("created = %d, want 2", p.created)
	}
}

// A stale handle must degrade to a fresh session and say so, not fail the run.
func TestResumeFailureFallsBackAndReports(t *testing.T) {
	ctx := context.Background()
	store := mem.NewStore()
	p := &resumableProvider{resumeErr: errors.New("session expired"), refPrefix: "fresh-"}

	if err := store.Sessions().Upsert(ctx, storage.SessionRecord{
		ID: "s1", AgentInstanceID: "main", RefDriver: "resumable", RefValue: "gone",
	}); err != nil {
		t.Fatal(err)
	}

	var observed []error
	h, err := New(Config{Provider: p, Store: store, OnError: func(err error) { observed = append(observed, err) }})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close(ctx) }()

	if _, err := h.OpenSession(ctx, SessionOptions{ID: "s1"}); err != nil {
		t.Fatalf("open after failed resume: %v", err)
	}
	if len(observed) == 0 {
		t.Fatal("failed resume was silent")
	}
	rec, err := store.Sessions().Get(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.RefValue != "fresh-s1" {
		t.Fatalf("ref was not replaced after fallback: %q", rec.RefValue)
	}
}
