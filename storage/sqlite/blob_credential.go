package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
)

// BlobStore is content-addressed object storage. Callers supply the digest, so
// a repeated Put of the same key is an idempotent overwrite of identical bytes.
type BlobStore struct {
	db *sql.DB
}

// Put implements storage.BlobStore.
func (b *BlobStore) Put(ctx context.Context, key string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("sqlite: read blob: %w", err)
	}
	_, err = b.db.ExecContext(ctx, `
INSERT INTO blobs(key, data) VALUES (?, ?)
ON CONFLICT(key) DO NOTHING`, key, data)
	if err != nil {
		return fmt.Errorf("sqlite: put blob: %w", err)
	}
	return nil
}

// Get implements storage.BlobStore.
func (b *BlobStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	var data []byte
	row := b.db.QueryRowContext(ctx, `SELECT data FROM blobs WHERE key = ?`, key)
	if err := row.Scan(&data); err != nil {
		return nil, translateSQLErr(err)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// Exists implements storage.BlobStore.
func (b *BlobStore) Exists(ctx context.Context, key string) (bool, error) {
	var one int
	row := b.db.QueryRowContext(ctx, `SELECT 1 FROM blobs WHERE key = ?`, key)
	err := row.Scan(&one)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	default:
		return false, fmt.Errorf("sqlite: exists blob: %w", err)
	}
}

// CredentialStore stores secrets scoped per environment/instance.
//
// The values are plaintext in the database file (mode 0600). Encrypting them
// requires a key, and a key stored next to the database protects nothing; the
// documented answer is the OS keyring implementation, with this one used where
// no keyring exists.
type CredentialStore struct {
	db *sql.DB
}

// Get implements storage.CredentialStore.
func (c *CredentialStore) Get(ctx context.Context, scope, name string) (string, error) {
	var value string
	row := c.db.QueryRowContext(ctx, `SELECT value FROM credentials WHERE scope = ? AND name = ?`, scope, name)
	if err := row.Scan(&value); err != nil {
		return "", translateSQLErr(err)
	}
	return value, nil
}

// Set implements storage.CredentialStore.
func (c *CredentialStore) Set(ctx context.Context, scope, name, value string) error {
	_, err := c.db.ExecContext(ctx, `
INSERT INTO credentials(scope, name, value) VALUES (?, ?, ?)
ON CONFLICT(scope, name) DO UPDATE SET value = excluded.value`, scope, name, value)
	if err != nil {
		return fmt.Errorf("sqlite: set credential: %w", err)
	}
	return nil
}

// Delete implements storage.CredentialStore.
func (c *CredentialStore) Delete(ctx context.Context, scope, name string) error {
	if _, err := c.db.ExecContext(ctx, `DELETE FROM credentials WHERE scope = ? AND name = ?`, scope, name); err != nil {
		return fmt.Errorf("sqlite: delete credential: %w", err)
	}
	return nil
}
