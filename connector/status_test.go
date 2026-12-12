package connector

import (
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/credential"
)

// storedFrom reduces a credential-store value the way the CLI does, so the
// tests exercise the same boundary the status command crosses.
func storedFrom(raw string) Stored {
	if raw == "" {
		return Stored{}
	}
	st := Stored{Present: true}
	if v, ok := credential.ParseOAuth(raw); ok {
		st.Refreshable = true
		st.ExpiresAt = v.ExpiresAt
	}
	return st
}

func oauthDoc(t *testing.T, expiresAt time.Time) string {
	t.Helper()
	raw, err := credential.OAuthValue{
		AccessToken:  "access",
		RefreshToken: "refresh",
		TokenURL:     "https://issuer.test/token",
		ClientID:     "client",
		ExpiresAt:    expiresAt,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDescribeReadsTheStoreHonestly(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	notion := agent.Connector{Name: "notion", Type: "notion", Secret: "notion"}
	github := agent.Connector{Name: "github", Type: "github", Secret: "gh"}

	t.Run("nothing stored", func(t *testing.T) {
		st := Describe(notion, storedFrom(""), now)
		if st.State != StateUnsigned || st.SignedIn() {
			t.Fatalf("status = %+v", st)
		}
		// The remedy has to be the right command for how this type signs in.
		if st.Remedy != "lipstick connectors login notion" {
			t.Fatalf("remedy = %q", st.Remedy)
		}
	})

	t.Run("token preset with nothing stored", func(t *testing.T) {
		st := Describe(github, storedFrom(""), now)
		if st.Remedy != "lipstick secrets set gh" {
			t.Fatalf("remedy = %q, want the secret name not the connector name", st.Remedy)
		}
	})

	t.Run("static token", func(t *testing.T) {
		st := Describe(notion, storedFrom("ntn_pasted"), now)
		if st.State != StateStatic || st.Refreshable || !st.SignedIn() {
			t.Fatalf("status = %+v", st)
		}
	})

	t.Run("refreshable and still valid", func(t *testing.T) {
		st := Describe(notion, storedFrom(oauthDoc(t, now.Add(45*time.Minute))), now)
		if st.State != StateRefreshable || !st.Refreshable || st.ExpiresAt.IsZero() {
			t.Fatalf("status = %+v", st)
		}
	})

	t.Run("expired but renewable", func(t *testing.T) {
		st := Describe(notion, storedFrom(oauthDoc(t, now.Add(-time.Minute))), now)
		// Expired is a description, not a failure: the next call renews it.
		if st.State != StateExpired || !st.SignedIn() || !st.Refreshable {
			t.Fatalf("status = %+v", st)
		}
	})

	t.Run("explicit mcp block", func(t *testing.T) {
		st := Describe(agent.Connector{
			Name:   "internal",
			Secret: "internal",
			MCP:    &agent.MCPEnvironment{Endpoint: "https://mcp.internal.test/mcp", Headers: map[string]string{"Authorization": "Bearer ${secret:internal}"}},
		}, storedFrom("tok"), now)
		if st.Type != "" || st.Auth != AuthToken || st.Endpoint != "" {
			t.Fatalf("status = %+v", st)
		}
	})
}

// Every state has to be distinguishable in one line of text, or a status
// command is a wall of rows nobody reads twice.
func TestStatesRenderDistinctly(t *testing.T) {
	now := time.Now()
	c := agent.Connector{Name: "n", Type: "notion", Secret: "n"}
	seen := map[State]bool{}
	for _, raw := range []string{"", "plain", oauthDoc(t, now.Add(time.Hour)), oauthDoc(t, now.Add(-time.Hour))} {
		seen[Describe(c, storedFrom(raw), now).State] = true
	}
	if len(seen) != 4 {
		t.Fatalf("states = %v, want four distinct outcomes", seen)
	}
}

// An unknown preset type cannot be described, but it must not be described as
// signed in either.
func TestDescribeUnknownTypeIsNotSignedIn(t *testing.T) {
	st := Describe(agent.Connector{Name: "x", Type: "nope", Secret: "x"}, Stored{}, time.Now())
	if st.SignedIn() || !strings.Contains(st.Remedy, "lipstick secrets set") {
		t.Fatalf("status = %+v", st)
	}
}
