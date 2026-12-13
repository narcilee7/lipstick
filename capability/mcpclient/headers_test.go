package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// A long-lived MCP connection outlives an access token. The transport is the
// only place that can ask for a fresh one per request without reconnecting, so
// this is the test that makes "the session renews itself" true rather than
// aspirational.
func TestHeaderRoundTripperResolvesPerRequest(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n := 0
	rt := headerRoundTripper{resolve: func(context.Context) (map[string]string, error) {
		n++
		return map[string]string{"Authorization": fmt.Sprintf("Bearer tok-%d", n)}, nil
	}}
	client := &http.Client{Transport: rt}

	for i := 0; i < 2; i++ {
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != "Bearer tok-1" || seen[1] != "Bearer tok-2" {
		t.Fatalf("authorization headers = %v, want one fresh token per request", seen)
	}
}

// A failed resolution is an error the agent can read, and the request is not
// sent with a stale or empty token.
func TestHeaderRoundTripperRefusesWithoutACredential(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
	}))
	defer srv.Close()

	rt := headerRoundTripper{resolve: func(context.Context) (map[string]string, error) {
		return nil, errors.New("connector notion: refresh: invalid_grant — run `lipstick connectors login notion`")
	}}
	client := &http.Client{Transport: rt}
	if _, err := client.Get(srv.URL); err == nil {
		t.Fatal("request went out without a credential")
	}
	if calls != 0 {
		t.Fatalf("server saw %d requests, want 0", calls)
	}
}

// A static header map is just a resolver that always answers the same thing.
func TestFixedHeaders(t *testing.T) {
	h, err := fixedHeaders(map[string]string{"Authorization": "Bearer x"})(context.Background())
	if err != nil || h["Authorization"] != "Bearer x" {
		t.Fatalf("headers = %v, err = %v", h, err)
	}
}
