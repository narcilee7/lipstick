package state_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/lipstick-dev/lipstick/state"
)

func TestStateRoundTrip(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "memory", "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "credentials.json"), []byte(`{"github":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "memory", "daemon", "MEMORY.md"), []byte("likes tea"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := state.Export(src, &buf); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := state.Import(dst, bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "memory", "daemon", "MEMORY.md"))
	if err != nil || string(got) != "likes tea" {
		t.Fatalf("memory = %q err=%v", got, err)
	}
	secret, err := os.ReadFile(filepath.Join(dst, "credentials.json"))
	if err != nil || !bytes.Contains(secret, []byte("secret")) {
		t.Fatalf("credentials = %q err=%v", secret, err)
	}

	bad := bytes.NewReader(buf.Bytes())
	// A second import of the same archive is idempotent.
	if err := state.Import(dst, bad); err != nil {
		t.Fatal(err)
	}
}
