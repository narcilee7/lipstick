package login

// A real OAuth flow, against a fake authorization server, with no network and
// no human. The fake is not a mock of our own code: it is an HTTP server that
// speaks the three specs the flow depends on (RFC 9728 discovery, RFC 7591
// registration, RFC 6749 + RFC 7636 authorization), so the thing under test is
// the sequence and the parameters, not a stubbed function.

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/credential"
)

// fakeAS is an MCP-shaped authorization server: discovery, registration,
// authorization and token endpoints.
type fakeAS struct {
	srv *httptest.Server

	mu            sync.Mutex
	registrations []map[string]any // one per DCR call
	authRequests  []url.Values     // one per authorize call
	exchanges     []url.Values     // one per token call
	refreshCalls  []url.Values

	requireResource bool // reject token exchanges without a resource indicator
	omitRefresh     bool // providers that never issue refresh tokens
	pkceFail        bool // reject every exchange, as a wrong verifier would
}

func newFakeAS(t *testing.T) *fakeAS {
	t.Helper()
	as := &fakeAS{}
	mux := http.NewServeMux()
	as.srv = httptest.NewServer(mux)
	t.Cleanup(as.srv.Close)

	// The authorization server is also the resource's origin here, so the
	// RFC 9728 document lives next to the MCP endpoint.
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"resource":              as.srv.URL + "/mcp",
			"authorization_servers": []string{as.srv.URL},
			"scopes_supported":      []string{"default"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                                as.srv.URL,
			"authorization_endpoint":                as.srv.URL + "/authorize",
			"token_endpoint":                        as.srv.URL + "/token",
			"registration_endpoint":                 as.srv.URL + "/register",
			"scopes_supported":                      []string{"default", "write"},
			"code_challenge_methods_supported":      []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"none"},
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("registration body: %v", err)
		}
		as.mu.Lock()
		as.registrations = append(as.registrations, body)
		as.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, map[string]any{"client_id": "client-1", "token_endpoint_auth_method": "none"})
	})
	// /authorize plays the person: it records the request and redirects back
	// with a code, exactly as a consent screen would.
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		as.mu.Lock()
		as.authRequests = append(as.authRequests, q)
		as.mu.Unlock()
		redirect := q.Get("redirect_uri")
		u, err := url.Parse(redirect)
		if err != nil {
			t.Errorf("redirect_uri %q: %v", redirect, err)
			return
		}
		rq := u.Query()
		rq.Set("code", "code-1")
		rq.Set("state", q.Get("state"))
		u.RawQuery = rq.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("token form: %v", err)
		}
		form := r.PostForm
		as.mu.Lock()
		if form.Get("grant_type") == "refresh_token" {
			as.refreshCalls = append(as.refreshCalls, form)
		} else {
			as.exchanges = append(as.exchanges, form)
		}
		as.mu.Unlock()
		if form.Get("grant_type") == "refresh_token" {
			writeJSON(w, map[string]any{"access_token": "refreshed-token", "expires_in": 3600})
			return
		}
		if as.pkceFail || form.Get("code") != "code-1" || form.Get("code_verifier") == "" {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{"error": "invalid_grant", "error_description": "code or PKCE verifier rejected"})
			return
		}
		if as.requireResource && form.Get("resource") == "" {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{"error": "invalid_target", "error_description": "resource indicator required"})
			return
		}
		out := map[string]any{"access_token": "access-1", "expires_in": 3600, "token_type": "Bearer"}
		if !as.omitRefresh {
			out["refresh_token"] = "refresh-1"
		}
		writeJSON(w, out)
	})
	return as
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// followBrowser stands in for the person: it opens the authorization URL
// programmatically, which drives the fake consent screen and the loopback
// callback. No listener is ever touched by a human.
//
// It is synchronous on purpose. The callback server is serving before Open is
// called, so a browser that returns immediately is the hardest case, not a
// racy one.
func followBrowser(t *testing.T) func(string) error {
	t.Helper()
	return func(rawurl string) error {
		resp, err := http.Get(rawurl)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		return nil
	}
}

func newStore(t *testing.T) credential.Store {
	t.Helper()
	store, err := credential.OpenFile(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestRunSignsInAndStoresARefreshableCredential(t *testing.T) {
	as := newFakeAS(t)
	store := newStore(t)
	ctx := context.Background()

	res, err := Run(ctx, Request{
		Type:     "notion",
		Endpoint: as.srv.URL + "/mcp",
		Secret:   "notion",
	}, Options{Store: store, Open: followBrowser(t), Wait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Refreshable || res.ClientID != "client-1" || res.Issuer != as.srv.URL {
		t.Fatalf("result = %+v", res)
	}

	// What was registered: a loopback redirect, a public client, both grants.
	if len(as.registrations) != 1 {
		t.Fatalf("registrations = %d", len(as.registrations))
	}
	reg := as.registrations[0]
	if got := reg["token_endpoint_auth_method"]; got != "none" {
		t.Fatalf("registered auth method = %v, want none for a loopback client", got)
	}
	uris, _ := reg["redirect_uris"].([]any)
	if len(uris) != 1 || !strings.HasPrefix(uris[0].(string), "http://127.0.0.1:") {
		t.Fatalf("redirect_uris = %v", reg["redirect_uris"])
	}
	grants, _ := reg["grant_types"].([]any)
	if len(grants) != 2 {
		t.Fatalf("grant_types = %v, want authorization_code + refresh_token", reg["grant_types"])
	}

	// PKCE and the resource indicator both reached the authorization request.
	auth := as.authRequests[0]
	if auth.Get("code_challenge_method") != "S256" || auth.Get("code_challenge") == "" {
		t.Fatalf("authorize request has no S256 challenge: %v", auth)
	}
	if auth.Get("resource") != as.srv.URL+"/mcp" {
		t.Fatalf("authorize resource = %q", auth.Get("resource"))
	}

	// The stored value is the self-refreshing shape, and it refreshes.
	raw, err := store.Get(ctx, "notion")
	if err != nil {
		t.Fatal(err)
	}
	if !credential.IsOAuth(raw) {
		t.Fatalf("stored value is not a refreshable oauth document: %q", raw)
	}
	refreshing := credential.WithOAuthClock(store, nil, func() time.Time {
		return time.Now().Add(2 * time.Hour) // past the 1h expiry
	})
	tok, err := refreshing.Get(ctx, "notion")
	if err != nil {
		t.Fatal(err)
	}
	if tok != "refreshed-token" {
		t.Fatalf("refreshed token = %q", tok)
	}
	if len(as.refreshCalls) != 1 {
		t.Fatalf("refresh calls = %d", len(as.refreshCalls))
	}
	// A public client identifies itself on refresh; a refresh without it is a 400.
	if as.refreshCalls[0].Get("client_id") != "client-1" {
		t.Fatalf("refresh sent client_id = %q", as.refreshCalls[0].Get("client_id"))
	}
}

// A server that only issues access tokens is still usable: the credential is a
// plain value, and the user is told it expires rather than discovering it later.
func TestRunWithoutARefreshTokenStoresAPlainValue(t *testing.T) {
	as := newFakeAS(t)
	as.omitRefresh = true
	store := newStore(t)

	res, err := Run(context.Background(), Request{Type: "x", Endpoint: as.srv.URL + "/mcp"},
		Options{Store: store, Open: followBrowser(t), Wait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if res.Refreshable {
		t.Fatal("claimed a refreshable credential without a refresh token")
	}
	raw, err := store.Get(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	if raw != "access-1" || credential.IsOAuth(raw) {
		t.Fatalf("stored = %q, want the plain access token", raw)
	}
}

func TestRunReportsARejectedExchange(t *testing.T) {
	as := newFakeAS(t)
	as.pkceFail = true
	store := newStore(t)

	_, err := Run(context.Background(), Request{Type: "x", Endpoint: as.srv.URL + "/mcp"},
		Options{Store: store, Open: followBrowser(t), Wait: 5 * time.Second})
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("err = %v, want the token endpoint's error", err)
	}
	// A failed sign-in must not leave a credential behind.
	if _, gerr := store.Get(context.Background(), "x"); gerr == nil {
		t.Fatal("failed sign-in wrote a credential")
	}
}

// The pasted-redirect path is how a sign-in finishes on a machine whose browser
// is elsewhere (SSH, a container, a daemon).
func TestRunAcceptsAPastedRedirect(t *testing.T) {
	as := newFakeAS(t)
	store := newStore(t)

	paste := &lazyPaste{t: t, as: as}
	res, err := Run(context.Background(), Request{Type: "notion", Endpoint: as.srv.URL + "/mcp"},
		Options{
			Store: store,
			OnURL: func(u string) { paste.authURL = u },
			// No browser: the person pastes what the redirect produced.
			Paste: paste,
			Wait:  5 * time.Second,
		})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Refreshable {
		t.Fatal("pasted sign-in stored no refresh token")
	}
}

// lazyPaste is the person at the keyboard: the redirect cannot be produced
// until the authorization URL exists, and the URL is announced during Run.
type lazyPaste struct {
	t       *testing.T
	as      *fakeAS
	authURL string
	once    sync.Once
	data    *strings.Reader
}

func (p *lazyPaste) Read(b []byte) (int, error) {
	p.once.Do(func() {
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
		resp, err := client.Get(p.authURL)
		if err != nil {
			p.t.Fatalf("resolve authorize URL: %v", err)
		}
		defer resp.Body.Close()
		loc := resp.Header.Get("Location")
		if loc == "" {
			p.t.Fatalf("authorize did not redirect (%s)", resp.Status)
		}
		p.data = strings.NewReader(loc)
	})
	return p.data.Read(b)
}

func authURLFunc(get func() string) func() string { return get }

func TestDiscoverRejectsAHostWithoutMetadata(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	_, _, err := Discover(context.Background(), srv.Client(), srv.URL+"/mcp")
	if err == nil {
		t.Fatal("discovered an authorization server that publishes nothing")
	}
	// The error has to say where it looked, or the next person debugs blind.
	if !strings.Contains(err.Error(), ".well-known/oauth-authorization-server") {
		t.Fatalf("error does not list the URLs tried: %v", err)
	}
}

// A server advertising only "plain" PKCE is refused: S256 is the requirement,
// not a preference.
func TestDiscoverRequiresS256(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "oauth-authorization-server") {
			writeJSON(w, map[string]any{
				"issuer":                           "https://issuer.test",
				"authorization_endpoint":           "https://issuer.test/authorize",
				"token_endpoint":                   "https://issuer.test/token",
				"code_challenge_methods_supported": []string{"plain"},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	store := newStore(t)
	_, err := Run(context.Background(), Request{Type: "x", Endpoint: srv.URL + "/mcp"},
		Options{Store: store, Wait: time.Second})
	if err == nil || !strings.Contains(err.Error(), "S256") {
		t.Fatalf("err = %v, want a refusal naming S256", err)
	}
}

// A client id supplied by hand skips registration entirely (servers without a
// registration endpoint).
func TestExplicitClientIDSkipsRegistration(t *testing.T) {
	as := newFakeAS(t)
	store := newStore(t)
	res, err := Run(context.Background(), Request{
		Type:     "x",
		Endpoint: as.srv.URL + "/mcp",
		ClientID: "hand-registered",
	}, Options{Store: store, Open: followBrowser(t), Wait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if len(as.registrations) != 0 {
		t.Fatalf("registered anyway: %v", as.registrations)
	}
	if res.ClientID != "hand-registered" {
		t.Fatalf("client id = %q", res.ClientID)
	}
}

func TestAwaitRejectsAStateMismatch(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		// A redirect that belongs to someone else's sign-in.
		for i := 0; i < 50; i++ {
			resp, err := http.Get("http://" + ln.Addr().String() + "/callback?code=c&state=other")
			if err == nil {
				resp.Body.Close()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	cb := startCallback(ln, "mine", false)
	defer cb.Close()
	if _, err := cb.wait(ctx, Options{Wait: 2 * time.Second}); err == nil ||
		!strings.Contains(err.Error(), "state mismatch") {
		t.Fatalf("err = %v, want a state mismatch", err)
	}
}
