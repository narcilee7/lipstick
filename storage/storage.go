package storage

import (
	"context"
	"io"
	"time"

	"github.com/lipstick-dev/lipstick/protocol"
)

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
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// RegistryStore holds domain metadata. Methods are typed per domain object;
// this port is extended alongside the agent/host packages, not genericized.
type RegistryStore interface {
	UpsertSession(ctx context.Context, rec SessionRecord) error
	GetSession(ctx context.Context, id string) (SessionRecord, error)
	ListSessions(ctx context.Context, agentInstanceID string) ([]SessionRecord, error)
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
