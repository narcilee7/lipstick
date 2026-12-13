package storage

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/lipstick-dev/lipstick/protocol"
)

// ErrNotFound is returned by every storage backend when a lookup misses. Ports
// are not allowed to leak backend-specific errors.
var ErrNotFound = errors.New("storage: not found")

// EventLog is the durable, append-only session event log. Implementations
// assign Seq on Append for durable events (monotonic per session, gaps
// allowed); ephemeral events return seq 0 and are not persisted.
// All implementations must pass the shared suite in storage/conformance.
type EventLog interface {
	Append(ctx context.Context, sessionID string, ev protocol.Event) (seq int64, err error)
	// Read returns durable events with seq > from, in order, at most limit.
	Read(ctx context.Context, sessionID string, from int64, limit int) ([]protocol.Event, error)
	Latest(ctx context.Context, sessionID string) (int64, error)
	// DeleteSession removes one session's durable events and reports how many
	// were removed. It is the primitive retention is built on: a session whose
	// events are gone can no longer be replayed, which is exactly the point.
	//
	// Sequence numbers restart from 0 for a deleted session, so both backends
	// agree on what a fresh session with the same id looks like.
	DeleteSession(ctx context.Context, sessionID string) (int, error)
}

type SessionRecord struct {
	ID              string
	AgentInstanceID string
	Name            string
	// Provider and Model are the session's resolved model preference,
	// decided when the session is created (a channel may override the
	// definition's default). Empty means "no preference": the harness keeps
	// its own default. lipstick carries the decision; it never proxies model
	// traffic (architecture §3.3).
	Provider string
	Model    string
	// RefDriver and RefValue are the driver-encoded resumable handle
	// (Claude session id, Codex thread id, Pi session path). Persisting them
	// is what lets a daemon reopen the same conversation after a restart
	// instead of starting a new harness session under an old id.
	RefDriver string
	RefValue  string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Principal is a person, independent of the platform they arrive on. Identity
// bindings collapse "the same you" across channels into one principal, which
// is what policy, routing and outbound addressing key on.
type PrincipalRecord struct {
	ID          string
	DisplayName string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// IdentityBinding maps one platform handle onto a principal. (Channel, UserID)
// is unique: one handle belongs to exactly one principal.
type IdentityBinding struct {
	PrincipalID string
	Channel     string
	UserID      string
	CreatedAt   time.Time
}

// RouteRecord is one row of the address book: the deterministic session key
// for a conversation place, and the session it resolves to. Inbound routing
// and outbound addressing read the same row, so a reply always lands where the
// conversation lives.
type RouteRecord struct {
	// SessionKey is derived, not assigned: agent::channel:surface.
	SessionKey      string
	AgentInstanceID string
	Channel         string
	SurfaceKind     string
	SurfaceID       string
	SessionID       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Repositories are the metadata ports. They are split per aggregate because a
// single interface over every domain object turns every new entity into a
// change across every backend (ADR-0007).
//
// Lookups that miss return ErrNotFound. Domain types carry no database tags:
// persistence shapes live in the backend as DTOs and are mapped explicitly.
type SessionRepo interface {
	Upsert(ctx context.Context, rec SessionRecord) error
	Get(ctx context.Context, id string) (SessionRecord, error)
	ListByInstance(ctx context.Context, agentInstanceID string) ([]SessionRecord, error)
	// List returns every session, newest first. Retention needs all of them;
	// no other caller should, because the answer grows with the database.
	List(ctx context.Context) ([]SessionRecord, error)
	// Delete removes one session record. Its events are a separate aggregate
	// (see EventLog.DeleteSession), so a caller that wants both gone deletes
	// events first: a session with no events is inert, a session record with
	// events and no owner is a leak.
	Delete(ctx context.Context, id string) error
}

type IdentityRepo interface {
	UpsertPrincipal(ctx context.Context, rec PrincipalRecord) error
	GetPrincipal(ctx context.Context, id string) (PrincipalRecord, error)

	// Bind is idempotent per (channel, userID): re-binding to the same
	// principal is a no-op, rebinding to another one moves the handle.
	Bind(ctx context.Context, b IdentityBinding) error
	Lookup(ctx context.Context, channel, userID string) (IdentityBinding, error)
	ListByIdentity(ctx context.Context, principalID string) ([]IdentityBinding, error)
}

type RouteRepo interface {
	// Put upserts by SessionKey, preserving CreatedAt.
	Put(ctx context.Context, r RouteRecord) error
	Get(ctx context.Context, sessionKey string) (RouteRecord, error)
	// BySession is the outbound direction: which conversation a session
	// answers in. Returns ErrNotFound when the session was created outside
	// any channel.
	BySession(ctx context.Context, sessionID string) (RouteRecord, error)
	ListByInstance(ctx context.Context, agentInstanceID string) ([]RouteRecord, error)
}

// Tx exposes the same repositories bound to one transaction. Every write inside
// a Tx commits together or not at all.
type Tx interface {
	Sessions() SessionRepo
	Identities() IdentityRepo
	Routes() RouteRepo
}

// Store is a backend's entry point for metadata.
//
// WithTx exists because routing needs it: creating a session and its route in
// two separate writes can leave a session that no conversation can reach.
type Store interface {
	Sessions() SessionRepo
	Identities() IdentityRepo
	Routes() RouteRepo
	WithTx(ctx context.Context, fn func(Tx) error) error
}

// BlobStore is content-addressed object storage for snapshots, transcripts
// and materialized artifacts. Keys are digests produced by the caller.
type BlobStore interface {
	Put(ctx context.Context, key string, r io.Reader) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Exists(ctx context.Context, key string) (bool, error)
}

// CredentialStore is scoped per environment/instance. Implementations back
// onto OS keyrings by default; values never enter logs or the event stream.
type CredentialStore interface {
	Get(ctx context.Context, scope, name string) (string, error)
	Set(ctx context.Context, scope, name, value string) error
	Delete(ctx context.Context, scope, name string) error
}
