package credential_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/credential"
)

func TestOAuthRefreshesBeforeInject(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if err := r.ParseForm(); err != nil || r.Form.Get("refresh_token") != "refresh-1" {
			http.Error(w, "bad refresh", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "access-2",
			"refresh_token": "refresh-2",
			"expires_in":    3600,
		})
	}))
	defer srv.Close()

	file, err := credential.OpenFile(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	raw, _ := json.Marshal(map[string]any{
		"access_token":  "access-1",
		"refresh_token": "refresh-1",
		"token_url":     srv.URL,
		"expires_at":    now.Add(-time.Minute),
	})
	if err := file.Set(t.Context(), "github", string(raw)); err != nil {
		t.Fatal(err)
	}
	if err := file.Set(t.Context(), "plain", "static-token"); err != nil {
		t.Fatal(err)
	}
	store := credential.WithOAuthClock(file, srv.Client(), func() time.Time { return now })

	got, err := store.Get(t.Context(), "github")
	if err != nil || got != "access-2" {
		t.Fatalf("access = %q err=%v", got, err)
	}
	if hits != 1 {
		t.Fatalf("refresh hits = %d", hits)
	}
	again, err := store.Get(t.Context(), "github")
	if err != nil || again != "access-2" || hits != 1 {
		t.Fatalf("second get = %q hits=%d err=%v", again, hits, err)
	}
	plain, err := store.Get(t.Context(), "plain")
	if err != nil || plain != "static-token" {
		t.Fatalf("plain = %q err=%v", plain, err)
	}
}
