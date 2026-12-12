package credential

import (
	"context"
	"errors"
	"testing"

	"github.com/99designs/keyring"
)

func TestKeyringStoreContract(t *testing.T) {
	ctx := context.Background()
	store := NewKeyringStore(keyring.NewArrayKeyring(nil))

	if _, err := store.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
	if err := store.Set(ctx, "token", "v1"); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, "token")
	if err != nil || got != "v1" {
		t.Fatalf("get = %q, %v", got, err)
	}
	if err := store.Set(ctx, "token", "v2"); err != nil {
		t.Fatal(err)
	}
	got, _ = store.Get(ctx, "token")
	if got != "v2" {
		t.Fatalf("overwrite = %q", got)
	}
	names, err := store.Names(ctx)
	if err != nil || len(names) != 1 || names[0] != "token" {
		t.Fatalf("names = %v, %v", names, err)
	}
	if err := store.Delete(ctx, "token"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "token"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete = %v", err)
	}
	if err := store.Set(ctx, " ", "x"); !errors.Is(err, ErrEmpty) {
		t.Fatalf("empty name = %v", err)
	}
}

func TestOpenSelectsBackend(t *testing.T) {
	t.Setenv("LIPSTICK_CREDENTIAL_BACKEND", "bogus")
	if _, err := Open(t.TempDir()); err == nil {
		t.Fatal("unknown backend accepted")
	}
	t.Setenv("LIPSTICK_CREDENTIAL_BACKEND", "")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := store.(*FileStore); !ok {
		t.Fatalf("default backend = %T, want FileStore", store)
	}
	if _, err := Open(""); err == nil {
		t.Fatal("file backend accepted an empty state dir")
	}
}
