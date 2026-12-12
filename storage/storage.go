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
	Provider  string
	Model     string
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

// RegistryStore holds domain metadata. Methods are typed per domain object;
// this port is extended alongside the agent/host packages, not genericized.
// Lookups that miss return ErrNotFound.
type RegistryStore interface {
	UpsertSession(ctx context.Context, rec SessionRecord) error
	GetSession(ctx context.Context, id string) (SessionRecord, error)
	ListSessions(ctx context.Context, agentInstanceID string) ([]SessionRecord, error)

	UpsertPrincipal(ctx context.Context, rec PrincipalRecord) error
	GetPrincipal(ctx context.Context, id string) (PrincipalRecord, error)

	// BindIdentity is idempotent per (channel, userID): re-binding to the
	// same principal is a no-op, rebinding to another one replaces it.
	BindIdentity(ctx context.Context, b IdentityBinding) error
	LookupIdentity(ctx context.Context, channel, userID string) (IdentityBinding, error)
	ListIdentities(ctx context.Context, principalID string) ([]IdentityBinding, error)

	// PutRoute upserts by SessionKey.
	PutRoute(ctx context.Context, r RouteRecord) error
	GetRoute(ctx context.Context, sessionKey string) (RouteRecord, error)
	// FindRouteBySession is the outbound direction: given the session an
	// event belongs to, which conversation do we answer in. Returns
	// ErrNotFound when the session was created outside any channel
	// (CLI/embedded runs).
	FindRouteBySession(ctx context.Context, sessionID string) (RouteRecord, error)
	ListRoutes(ctx context.Context, agentInstanceID string) ([]RouteRecord, error)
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
