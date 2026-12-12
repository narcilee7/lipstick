package main

import (
	"path/filepath"
	"testing"

	"github.com/lipstick-dev/lipstick/credential"
)

func TestExpandSecretFlagsResolvesReferences(t *testing.T) {
	t.Setenv("LIPSTICK_CREDENTIAL_BACKEND", "file")
	dir := t.TempDir()
	store, err := credential.OpenFile(filepath.Join(dir, "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(t.Context(), "tg", "bot-token"); err != nil {
		t.Fatal(err)
	}
	token := "${secret:tg}"
	plain := "already"
	if err := expandSecretFlags(dir, &token, &plain); err != nil {
		t.Fatal(err)
	}
	if token != "bot-token" || plain != "already" {
		t.Fatalf("token=%q plain=%q", token, plain)
	}
	missing := "${secret:nope}"
	if err := expandSecretFlags(dir, &missing); err == nil {
		t.Fatal("missing secret was accepted")
	}
}
