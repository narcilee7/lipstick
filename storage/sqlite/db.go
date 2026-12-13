// Package sqlite is the local default storage backend (ADR-0001, ADR-0007):
// pure-Go SQLite via modernc (no cgo), GORM for metadata CRUD, explicit SQL for
// the event log, and versioned migrations.
//
// Division of labor, which is the point of the design:
//
//   - model/    DTOs; the only place gorm tags exist.
//   - this file store wiring, transactions, migrations.
//   - repo.go   DTO ⇄ domain mapping (thin, explicit).
//   - eventlog.go  explicit SQL: sequence allocation must be atomic.
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/pressly/goose/v3"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/lipstick-dev/lipstick/storage"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// DB is an open SQLite database serving every storage port.
type DB struct {
	gormDB      *gorm.DB
	sqlDB       *sql.DB
	store       *Store
	eventLog    *EventLog
	blobs       *BlobStore
	credentials *CredentialStore
}

var (
	_ storage.Store           = (*Store)(nil)
	_ storage.EventLog        = (*EventLog)(nil)
	_ storage.BlobStore       = (*BlobStore)(nil)
	_ storage.CredentialStore = (*CredentialStore)(nil)
)

// Open opens (creating if needed) the database at path and migrates it forward.
func Open(path string) (*DB, error) {
	if path == "" {
		return nil, errors.New("sqlite: path is required")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("sqlite: create dir: %w", err)
		}
	}

	// WAL keeps readers from blocking the writer; busy_timeout makes
	// concurrent writers wait instead of failing with SQLITE_BUSY.
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	gormDB, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		// Migrations are versioned files, never AutoMigrate (ADR-0007).
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, fmt.Errorf("sqlite: open: %w", err)
	}
	sqlDB, err := gormDB.DB()
	if err != nil {
		return nil, fmt.Errorf("sqlite: handle: %w", err)
	}
	// One writer avoids SQLITE_BUSY storms on event appends; WAL still lets
	// readers run concurrently.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("sqlite: ping: %w", err)
	}
	if err := migrate(sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	// The file can hold credentials, so it is owner-only.
	if err := os.Chmod(path, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("sqlite: chmod: %w", err)
	}

	return &DB{
		gormDB:      gormDB,
		sqlDB:       sqlDB,
		store:       &Store{db: gormDB},
		eventLog:    &EventLog{db: sqlDB},
		blobs:       &BlobStore{db: sqlDB},
		credentials: &CredentialStore{db: sqlDB},
	}, nil
}

// Store returns the metadata ports.
func (d *DB) Store() storage.Store { return d.store }

// EventLog returns the event log port.
func (d *DB) EventLog() storage.EventLog { return d.eventLog }

// Blobs returns the blob port.
func (d *DB) Blobs() storage.BlobStore { return d.blobs }

// Credentials returns the credential port.
func (d *DB) Credentials() storage.CredentialStore { return d.credentials }

// Close releases the handle.
func (d *DB) Close() error { return d.sqlDB.Close() }

func migrate(db *sql.DB) error {
	goose.SetBaseFS(migrationsFS)
	defer goose.SetBaseFS(nil)
	// Migrations are operational output, not application logs; keep the
	// library quiet so `go test` output stays readable.
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("sqlite3"); err != nil {
		return fmt.Errorf("sqlite: dialect: %w", err)
	}
	if err := goose.Up(db, "migrations"); err != nil {
		return fmt.Errorf("sqlite: migrate: %w", err)
	}
	return nil
}

// Store is the metadata backend.
//
// Every method takes the *gorm.DB to run against, so the same repository code
// serves both autocommit and transaction paths — the transaction is the
// difference between them, not a parallel implementation.
type Store struct {
	db *gorm.DB
}

var _ storage.Store = (*Store)(nil)

// Sessions implements storage.Store.
func (s *Store) Sessions() storage.SessionRepo { return sessionRepo{db: s.db} }

// Identities implements storage.Store.
func (s *Store) Identities() storage.IdentityRepo { return identityRepo{db: s.db} }

// Routes implements storage.Store.
func (s *Store) Routes() storage.RouteRepo { return routeRepo{db: s.db} }

// WithTx runs fn in one transaction; a returned error rolls everything back.
func (s *Store) WithTx(ctx context.Context, fn func(storage.Tx) error) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(&txState{db: tx})
	})
}

// txState implements storage.Tx.
type txState struct {
	db *gorm.DB
}

func (t *txState) Sessions() storage.SessionRepo    { return sessionRepo{db: t.db} }
func (t *txState) Identities() storage.IdentityRepo { return identityRepo{db: t.db} }
func (t *txState) Routes() storage.RouteRepo        { return routeRepo{db: t.db} }

// translateErr maps the ORM's not-found sentinel onto the storage port's, so
// callers never import gorm to detect a miss.
func translateErr(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return storage.ErrNotFound
	}
	return err
}

// translateSQLErr does the same for the explicit-SQL paths, which see
// database/sql's sentinel rather than the ORM's.
func translateSQLErr(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return storage.ErrNotFound
	}
	return err
}

func toNanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixNano()
}

func fromNanos(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

// Vacuum compacts the database after deletions. SQLite does not shrink on
// DELETE: rows are freed for reuse inside the file, so a daemon that prunes old
// sessions keeps a file sized for its busiest week.
//
// The checkpoint comes first and is not optional. In WAL mode (the mode this
// backend opens with) the recent writes live in the -wal file, so VACUUM on the
// main file alone can leave a directory *larger* than before — measured here:
// 1.5 MB → 2.6 MB. Checkpointing truncates the WAL into the database, and then
// VACUUM is the shrink it claims to be.
func (db *DB) Vacuum(ctx context.Context) error {
	if _, err := db.sqlDB.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return fmt.Errorf("sqlite: checkpoint before vacuum: %w", err)
	}
	// VACUUM cannot run inside a transaction, and it needs room to write the
	// new file next to the old one.
	if _, err := db.sqlDB.ExecContext(ctx, "VACUUM"); err != nil {
		return fmt.Errorf("sqlite: vacuum: %w", err)
	}
	return nil
}
