package credential_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/credential"
)

func open(t *testing.T) *credential.FileStore {
	t.Helper()
	store, err := credential.OpenFile(filepath.Join(t.TempDir(), "nested", "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestSetGetDeleteAndPermissions(t *testing.T) {
	ctx := context.Background()
	store := open(t)
	if err := store.Set(ctx, "token", "s3cret"); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, "token")
	if err != nil || got != "s3cret" {
		t.Fatalf("get = %q, %v", got, err)
	}
	names, err := store.Names(ctx)
	if err != nil || len(names) != 1 || names[0] != "token" {
		t.Fatalf("names = %v, %v", names, err)
	}
	if err := store.Delete(ctx, "token"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "token"); !errors.Is(err, credential.ErrNotFound) {
		t.Fatalf("after delete = %v", err)
	}
}

func TestFileIsOwnerOnly(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(dir, "credentials.json")
	store, err := credential.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "k", "v"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %o", dirInfo.Mode().Perm())
	}
}

func TestResolveAndMissingSecret(t *testing.T) {
	ctx := context.Background()
	store := open(t)
	if err := store.Set(ctx, "token", "abc"); err != nil {
		t.Fatal(err)
	}
	got, err := credential.Resolve(ctx, "Bearer ${secret:token}", store)
	if err != nil || got != "Bearer abc" {
		t.Fatalf("resolve = %q, %v", got, err)
	}
	if _, err := credential.Resolve(ctx, "${secret:missing}", store); !errors.Is(err, credential.ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
	if _, err := credential.Resolve(ctx, "${secret:token", store); err == nil {
		t.Fatal("unterminated reference accepted")
	}

	env, err := credential.ResolveMap(ctx, map[string]string{"A": "${secret:token}", "B": "plain"}, store)
	if err != nil || env["A"] != "abc" || env["B"] != "plain" {
		t.Fatalf("map = %v, %v", env, err)
	}
	if _, err := credential.ResolveMap(ctx, map[string]string{"A": "${secret:nope}"}, store); !errors.Is(err, credential.ErrNotFound) {
		t.Fatalf("map missing = %v", err)
	}
	if _, err := credential.ResolveMap(ctx, map[string]string{"A": "${secret:x}"}, nil); err == nil || !strings.Contains(err.Error(), "no store") {
		t.Fatalf("nil store = %v", err)
	}
}

// Redaction needs to know which resolved values were secrets. Asking the
// resolver is more reliable than re-parsing the references at every call site.
func TestResolveTrackedReportsSecretValues(t *testing.T) {
	ctx := context.Background()
	store, err := credential.OpenFile(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "notion", "tok-abcdef123456"); err != nil {
		t.Fatal(err)
	}

	got, secrets, err := credential.ResolveTracked(ctx, map[string]string{
		"NOTION_TOKEN": "${secret:notion}",
		"REGION":       "eu-west-1",
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	if got["NOTION_TOKEN"] != "tok-abcdef123456" || got["REGION"] != "eu-west-1" {
		t.Fatalf("resolved = %v", got)
	}
	if len(secrets) != 1 || secrets[0].Name != "notion" || secrets[0].Value != "tok-abcdef123456" {
		t.Fatalf("secrets = %+v, want exactly the one that came from the store", secrets)
	}
}
