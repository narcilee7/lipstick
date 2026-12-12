// Blob and credential conformance. ADR-0001 says every storage backend runs the
// same suite, so the mem backend and the SQLite backend prove the same contract
// instead of each defining its own idea of "not found" or overwrite semantics.
package conformance

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/storage"
)

func RunBlobSuite(t *testing.T, newStore func() storage.BlobStore) {
	t.Helper()
	ctx := context.Background()

	t.Run("missing key reports ErrNotFound", func(t *testing.T) {
		s := newStore()
		if _, err := s.Get(ctx, "sha256:missing"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Get miss = %v, want ErrNotFound", err)
		}
		exists, err := s.Exists(ctx, "sha256:missing")
		if err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Fatal("Exists reported a missing key as present")
		}
	})

	t.Run("put then get round-trips bytes", func(t *testing.T) {
		s := newStore()
		payload := []byte("resource snapshot\nwith newlines\n")
		if err := s.Put(ctx, "sha256:abc", bytes.NewReader(payload)); err != nil {
			t.Fatal(err)
		}
		rc, err := s.Get(ctx, "sha256:abc")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rc.Close() }()
		got, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("got %q, want %q", got, payload)
		}
		exists, err := s.Exists(ctx, "sha256:abc")
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatal("Exists = false after Put")
		}
	})

	t.Run("empty blob is storable and distinguishable from missing", func(t *testing.T) {
		s := newStore()
		if err := s.Put(ctx, "sha256:empty", bytes.NewReader(nil)); err != nil {
			t.Fatal(err)
		}
		rc, err := s.Get(ctx, "sha256:empty")
		if err != nil {
			t.Fatalf("empty blob unreadable: %v", err)
		}
		defer func() { _ = rc.Close() }()
		got, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Fatalf("empty blob returned %q", got)
		}
		exists, err := s.Exists(ctx, "sha256:empty")
		if err != nil || !exists {
			t.Fatalf("Exists = %v, %v; want true", exists, err)
		}
	})

	// Content addressing means the same key always names the same bytes, so a
	// second Put of identical content must be a no-op rather than an error.
	t.Run("put is idempotent for the same content", func(t *testing.T) {
		s := newStore()
		if err := s.Put(ctx, "sha256:dup", strings.NewReader("same")); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(ctx, "sha256:dup", strings.NewReader("same")); err != nil {
			t.Fatalf("second put = %v", err)
		}
		rc, err := s.Get(ctx, "sha256:dup")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rc.Close() }()
		got, _ := io.ReadAll(rc)
		if string(got) != "same" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("keys are independent", func(t *testing.T) {
		s := newStore()
		for _, k := range []string{"sha256:a", "sha256:b"} {
			if err := s.Put(ctx, k, strings.NewReader(k)); err != nil {
				t.Fatal(err)
			}
		}
		for _, k := range []string{"sha256:a", "sha256:b"} {
			rc, err := s.Get(ctx, k)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(rc)
			_ = rc.Close()
			if string(got) != k {
				t.Fatalf("%s = %q", k, got)
			}
		}
	})
}

func RunCredentialSuite(t *testing.T, newStore func(t testing.TB) storage.CredentialStore) {
	t.Helper()
	ctx := context.Background()

	t.Run("missing credential reports ErrNotFound", func(t *testing.T) {
		s := newStore(t)
		if _, err := s.Get(ctx, "telegram", "bot_token"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Get miss = %v, want ErrNotFound", err)
		}
	})

	t.Run("set then get round-trips", func(t *testing.T) {
		s := newStore(t)
		if err := s.Set(ctx, "telegram", "bot_token", "123:secret"); err != nil {
			t.Fatal(err)
		}
		got, err := s.Get(ctx, "telegram", "bot_token")
		if err != nil {
			t.Fatal(err)
		}
		if got != "123:secret" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("set overwrites", func(t *testing.T) {
		s := newStore(t)
		if err := s.Set(ctx, "telegram", "bot_token", "old"); err != nil {
			t.Fatal(err)
		}
		if err := s.Set(ctx, "telegram", "bot_token", "new"); err != nil {
			t.Fatal(err)
		}
		got, err := s.Get(ctx, "telegram", "bot_token")
		if err != nil {
			t.Fatal(err)
		}
		if got != "new" {
			t.Fatalf("got %q, want new", got)
		}
	})

	t.Run("delete removes and is idempotent", func(t *testing.T) {
		s := newStore(t)
		if err := s.Set(ctx, "telegram", "bot_token", "x"); err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(ctx, "telegram", "bot_token"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx, "telegram", "bot_token"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Get after delete = %v, want ErrNotFound", err)
		}
		if err := s.Delete(ctx, "telegram", "bot_token"); err != nil {
			t.Fatalf("second delete = %v, want nil", err)
		}
	})

	// Scopes are isolation boundaries: the same name in two environments must
	// not collide, or one agent's token leaks into another's session.
	t.Run("scopes are isolated", func(t *testing.T) {
		s := newStore(t)
		if err := s.Set(ctx, "env-a", "token", "a"); err != nil {
			t.Fatal(err)
		}
		if err := s.Set(ctx, "env-b", "token", "b"); err != nil {
			t.Fatal(err)
		}
		for scope, want := range map[string]string{"env-a": "a", "env-b": "b"} {
			got, err := s.Get(ctx, scope, "token")
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("%s = %q, want %q", scope, got, want)
			}
		}
	})
}
