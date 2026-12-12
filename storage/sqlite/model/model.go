// Package model holds the persistence DTOs for the SQLite backend.
//
// These types are the only place gorm tags may appear (ADR-0007). They exist so
// a schema change does not ripple into caller-facing domain types: the two have
// different reasons to change, so they are different types even when their
// fields currently match one to one.
package model

// Session is the sessions table.
type Session struct {
	ID              string `gorm:"column:id;primaryKey"`
	AgentInstanceID string `gorm:"column:agent_instance_id"`
	Name            string `gorm:"column:name"`
	Provider        string `gorm:"column:provider"`
	Model           string `gorm:"column:model"`
	RefDriver       string `gorm:"column:ref_driver"`
	RefValue        string `gorm:"column:ref_value"`
	// Timestamps are unix nanoseconds: SQLite has no time type, and integers
	// keep ordering exact and dialect-neutral.
	CreatedAt int64 `gorm:"column:created_at"`
	UpdatedAt int64 `gorm:"column:updated_at"`
}

// TableName fixes the table for GORM.
func (Session) TableName() string { return "sessions" }

// Principal is the principals table.
type Principal struct {
	ID          string `gorm:"column:id;primaryKey"`
	DisplayName string `gorm:"column:display_name"`
	CreatedAt   int64  `gorm:"column:created_at"`
	UpdatedAt   int64  `gorm:"column:updated_at"`
}

// TableName fixes the table for GORM.
func (Principal) TableName() string { return "principals" }

// IdentityBinding is the identity_bindings table. (Channel, UserID) is the
// primary key, which is what makes a handle unique.
type IdentityBinding struct {
	Channel     string `gorm:"column:channel;primaryKey"`
	UserID      string `gorm:"column:user_id;primaryKey"`
	PrincipalID string `gorm:"column:principal_id"`
	CreatedAt   int64  `gorm:"column:created_at"`
}

// TableName fixes the table for GORM.
func (IdentityBinding) TableName() string { return "identity_bindings" }

// Route is the routes table.
type Route struct {
	SessionKey      string `gorm:"column:session_key;primaryKey"`
	AgentInstanceID string `gorm:"column:agent_instance_id"`
	Channel         string `gorm:"column:channel"`
	SurfaceKind     string `gorm:"column:surface_kind"`
	SurfaceID       string `gorm:"column:surface_id"`
	SessionID       string `gorm:"column:session_id"`
	CreatedAt       int64  `gorm:"column:created_at"`
	UpdatedAt       int64  `gorm:"column:updated_at"`
}

// TableName fixes the table for GORM.
func (Route) TableName() string { return "routes" }

// Event is the events table. It is written by explicit SQL, not GORM, because
// the sequence number must be allocated atomically inside the insert
// (ADR-0007). The DTO still exists so scans have a declared shape.
type Event struct {
	SessionID string `gorm:"column:session_id"`
	Seq       int64  `gorm:"column:seq"`
	RunID     string `gorm:"column:run_id"`
	Type      string `gorm:"column:type"`
	Payload   []byte `gorm:"column:payload"`
	Raw       []byte `gorm:"column:raw"`
}

// TableName fixes the table for GORM.
func (Event) TableName() string { return "events" }

// Blob is the blobs table.
type Blob struct {
	Key  string `gorm:"column:key;primaryKey"`
	Data []byte `gorm:"column:data"`
}

// TableName fixes the table for GORM.
func (Blob) TableName() string { return "blobs" }

// Credential is the credentials table.
type Credential struct {
	Scope string `gorm:"column:scope;primaryKey"`
	Name  string `gorm:"column:name;primaryKey"`
	Value string `gorm:"column:value"`
}

// TableName fixes the table for GORM.
func (Credential) TableName() string { return "credentials" }
