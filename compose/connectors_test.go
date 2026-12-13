package compose

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/credential"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/host"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/redact"
)

func githubDef(mode agent.ApprovalsMode, allow []string) agent.Definition {
	return agent.Definition{
		Name:      "a",
		Harness:   "fake",
		Approvals: mode,
		ApprovalPolicy: &agent.ApprovalPolicy{
			Allow: allow,
		},
		Connectors: []agent.Connector{{
			Name:   "github",
			Secret: "github",
			MCP: &agent.MCPEnvironment{
				Command: []string{"github-mcp"},
				Env:     map[string]string{"GITHUB_TOKEN": "${secret:github}"},
			},
		}},
	}
}

func TestConnectorSecretReachesTheServerAndRevokeClosesIt(t *testing.T) {
	ctx := context.Background()
	store, err := credential.OpenFile(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "github", "tok-1"); err != nil {
		t.Fatal(err)
	}
	envs, err := buildConnectors(githubDef(agent.ApprovalsAsk, nil), store, redact.New())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := envs[0].Open(ctx, environment.SessionSpec{ID: "run"})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := sess.ToolSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sources[0].Name != "github" || sources[0].Env["GITHUB_TOKEN"] != "tok-1" {
		t.Fatalf("source = %+v", sources[0])
	}

	if err := store.Delete(ctx, "github"); err != nil {
		t.Fatal(err)
	}
	if _, err := buildConnectors(githubDef(agent.ApprovalsAsk, nil), store, redact.New()); err == nil {
		t.Fatal("revoked secret still signed the connector in")
	}
}

func TestConnectorGuardNamesTheConsequence(t *testing.T) {
	ctx := context.Background()
	deny := connectorGuard(githubDef(agent.ApprovalsDeny, []string{"github__list"}), host.NewBroker(), &eventPublisher{}, "s1")
	if err := deny(ctx, "ws__fs_read", nil); err != nil {
		t.Fatalf("workspace tool was gated: %v", err)
	}
	if err := deny(ctx, "github__list_issues", nil); err != nil {
		t.Fatalf("allowed prefix was refused: %v", err)
	}
	if err := deny(ctx, "github__create_issue", nil); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("create = %v, want refused", err)
	}

	broker := host.NewBroker()
	pub := &eventPublisher{}
	seen := make(chan protocol.Event, 4)
	pub.bind(func(ev protocol.Event) { seen <- ev })
	ask := connectorGuard(githubDef(agent.ApprovalsAsk, nil), broker, pub, "s1")

	done := make(chan error, 1)
	go func() {
		done <- ask(ctx, "github__create_issue", nil)
	}()
	var req protocol.ApprovalRequestPayload
	select {
	case ev := <-seen:
		p, ok := ev.Payload.(protocol.ApprovalRequestPayload)
		if !ok || ev.Type != protocol.EventApprovalRequest {
			t.Fatalf("first event = %+v", ev)
		}
		req = p
	case <-time.After(2 * time.Second):
		t.Fatal("ask mode did not publish an approval")
	}
	if req.Title != "github__create_issue" {
		t.Fatalf("title = %q", req.Title)
	}
	if err := broker.Resolve(ctx, "s1", req.ApprovalID, protocol.DecisionAllowOnce, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("approval did not release the tool call")
	}
}

// A preset connector is not a shortcut around the binding: the secret still has
// to exist, it still reaches the server, and the expansion stays the same shape
// as a hand-written mcp block (ADR-0040).
func TestPresetConnectorBindsAnHTTPToolSource(t *testing.T) {
	ctx := context.Background()
	store, err := credential.OpenFile(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "github", "tok-1"); err != nil {
		t.Fatal(err)
	}
	def := agent.Definition{
		Name:    "a",
		Harness: "fake",
		Connectors: []agent.Connector{{
			Name:   "github",
			Type:   "github",
			Secret: "github",
		}},
	}
	envs, err := buildConnectors(def, store, redact.New())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := envs[0].Open(ctx, environment.SessionSpec{ID: "run"})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := sess.ToolSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	src := sources[0]
	if src.Transport != "http" || src.Endpoint == "" {
		t.Fatalf("source = %+v", src)
	}
	// The token is resolved per request, not captured here (ADR-0041).
	if src.HeadersFunc == nil {
		t.Fatal("http preset has no per-request header resolver")
	}
	headers, err := src.HeadersFunc(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := headers["Authorization"]; got != "Bearer tok-1" {
		t.Fatalf("Authorization = %q, want the resolved token", got)
	}
	if _, ok := src.Env["GITHUB_PERSONAL_ACCESS_TOKEN"]; ok {
		t.Fatal("http preset leaked a stdio env var")
	}

	if err := store.Delete(ctx, "github"); err != nil {
		t.Fatal(err)
	}
	if _, err := buildConnectors(def, store, redact.New()); err == nil {
		t.Fatal("revoked secret still signed the preset connector in")
	}
}

// The expanded spec must carry a reference, never a value: this is the struct
// that is hashed, logged and audited. Both injection sites are covered, because
// a preset that switched transports would otherwise quietly lose the check.
func TestPresetConnectorExpansionCarriesNoValue(t *testing.T) {
	stdio, err := connectorEnvironment(agent.Connector{Name: "slack", Type: "slack", Secret: "slack"})
	if err != nil {
		t.Fatal(err)
	}
	if got := stdio.Env["SLACK_MCP_XOXP_TOKEN"]; got != "${secret:slack}" {
		t.Fatalf("env = %q, want the reference", got)
	}

	hosted, err := connectorEnvironment(agent.Connector{Name: "notion", Type: "notion", Secret: "notion"})
	if err != nil {
		t.Fatal(err)
	}
	if got := hosted.Headers["Authorization"]; got != "Bearer ${secret:notion}" {
		t.Fatalf("header = %q, want the prefixed reference", got)
	}
}

// A definition built in Go (not loaded from YAML) has no agentfile validation
// pass in front of it, so composition has to be the second gate.
func TestPresetConnectorUnknownTypeFailsAtComposition(t *testing.T) {
	_, err := connectorEnvironment(agent.Connector{Name: "x", Type: "nosuch", Secret: "x"})
	if err == nil {
		t.Fatal("unknown preset type was composed")
	}
}

// The token a session starts with is not the token it ends with. A connector
// bound over HTTP asks the credential store on every request, so rotation, a
// refresh, or a re-login takes effect without rebuilding the session.
func TestHTTPConnectorResolvesItsTokenPerRequest(t *testing.T) {
	ctx := context.Background()
	store, err := credential.OpenFile(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "notion", "ntn_first"); err != nil {
		t.Fatal(err)
	}
	def := agent.Definition{
		Name:       "a",
		Harness:    "fake",
		Connectors: []agent.Connector{{Name: "notion", Type: "notion", Secret: "notion"}},
	}
	envs, err := buildConnectors(def, store, redact.New())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := envs[0].Open(ctx, environment.SessionSpec{ID: "run"})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := sess.ToolSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	src := sources[0]

	if src.HeadersFunc == nil {
		t.Fatal("http connector has no per-request header resolver")
	}
	if _, ok := src.Headers["Authorization"]; ok {
		t.Fatalf("a resolved token was baked into the bound source: %+v", src.Headers)
	}

	first, err := src.HeadersFunc(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first["Authorization"] != "Bearer ntn_first" {
		t.Fatalf("first request header = %q", first["Authorization"])
	}

	// The owner re-signs in (or the store refreshes) while the session runs.
	if err := store.Set(ctx, "notion", "ntn_second"); err != nil {
		t.Fatal(err)
	}
	second, err := src.HeadersFunc(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second["Authorization"] != "Bearer ntn_second" {
		t.Fatalf("second request header = %q, want the new credential", second["Authorization"])
	}
}

// When the credential is gone the tool call fails with the command that fixes
// it, instead of a 401 the model has to guess about.
func TestHTTPConnectorErrorNamesTheRemedy(t *testing.T) {
	ctx := context.Background()
	store, err := credential.OpenFile(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "notion", "ntn_first"); err != nil {
		t.Fatal(err)
	}
	def := agent.Definition{
		Name:       "a",
		Harness:    "fake",
		Connectors: []agent.Connector{{Name: "notion", Type: "notion", Secret: "notion"}},
	}
	envs, err := buildConnectors(def, store, redact.New())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := envs[0].Open(ctx, environment.SessionSpec{ID: "run"})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := sess.ToolSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "notion"); err != nil {
		t.Fatal(err)
	}
	if _, err := sources[0].HeadersFunc(ctx); err == nil {
		t.Fatal("resolved headers from a revoked credential")
	} else if !strings.Contains(err.Error(), "connectors login notion") {
		t.Fatalf("error does not name the remedy: %v", err)
	}
}

// A stdio connector is spawned with one environment; its headers are resolved
// once, and the test says so rather than pretending otherwise.
func TestStdioConnectorResolvesHeadersAtBindTime(t *testing.T) {
	ctx := context.Background()
	store, err := credential.OpenFile(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "brave", "brave_key"); err != nil {
		t.Fatal(err)
	}
	def := agent.Definition{
		Name:       "a",
		Harness:    "fake",
		Connectors: []agent.Connector{{Name: "brave-search", Type: "brave-search", Secret: "brave"}},
	}
	envs, err := buildConnectors(def, store, redact.New())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := envs[0].Open(ctx, environment.SessionSpec{ID: "run"})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := sess.ToolSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	src := sources[0]
	if src.HeadersFunc != nil {
		t.Fatal("stdio source has a per-request resolver; a spawned process cannot use one")
	}
	if src.Env["BRAVE_API_KEY"] != "brave_key" {
		t.Fatalf("env = %+v", src.Env)
	}
}

// The whole chain, wired the way a session wires it: an expired OAuth
// credential, the refreshing store from `credential.WithOAuth`, and a
// per-request resolver. Two expiries in a row, both renewed mid-session — this
// is "you do not sign in again" as a test rather than a sentence in a README.
func TestHTTPConnectorRenewsTwiceInsideOneSession(t *testing.T) {
	ctx := context.Background()

	var mu sync.Mutex
	issued := 0
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		issued++
		n := issued
		mu.Unlock()
		if err := r.ParseForm(); err != nil {
			t.Errorf("token form: %v", err)
		}
		if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("client_id") != "client-1" {
			t.Errorf("refresh request = %v", r.PostForm)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"fresh-%d","refresh_token":"refresh-%d","expires_in":3600}`, n, n)
	}))
	defer tokenSrv.Close()

	store, err := credential.OpenFile(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	expired := credential.OAuthValue{
		AccessToken:  "stale",
		RefreshToken: "refresh-0",
		TokenURL:     tokenSrv.URL,
		ClientID:     "client-1",
		ExpiresAt:    now.Add(-time.Hour),
	}.Encode
	raw, err := expired()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "notion", raw); err != nil {
		t.Fatal(err)
	}

	// Exactly the wrapper compose/session.go applies before building the tool
	// plane, with a clock the test can move.
	refreshing := credential.WithOAuthClock(store, tokenSrv.Client(), func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})

	def := agent.Definition{
		Name:       "a",
		Harness:    "fake",
		Connectors: []agent.Connector{{Name: "notion", Type: "notion", Secret: "notion"}},
	}
	envs, err := buildConnectors(def, refreshing, redact.New())
	if err != nil {
		t.Fatalf("expired credential should refresh rather than refuse the session: %v", err)
	}
	sess, err := envs[0].Open(ctx, environment.SessionSpec{ID: "run"})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := sess.ToolSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	src := sources[0]

	first, err := src.HeadersFunc(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first["Authorization"] != "Bearer fresh-1" {
		t.Fatalf("first request = %q, want the refreshed token", first["Authorization"])
	}

	// An hour passes inside the same session; the token expires again.
	mu.Lock()
	now = now.Add(2 * time.Hour)
	mu.Unlock()

	second, err := src.HeadersFunc(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second["Authorization"] != "Bearer fresh-2" {
		t.Fatalf("second request = %q, want a second renewal", second["Authorization"])
	}
}
