package connector

// Status: what the store currently holds for one connector.
//
// The question this answers is the one the owner actually has after a few weeks
// away: "which of the systems my agent is signed into still works?" The answer
// lives in two places — the declaration (what should be signed in) and the
// credential store (what is) — so this file is the pure part of comparing them:
// given a declaration and a stored value, say what that value is.
//
// It reads no store and makes no network call. Whether a refresh *works* is a
// question only the provider can answer, and asking it on a status command
// would make `status` a thing that sometimes fails the network.

import (
	"time"

	"github.com/lipstick-dev/lipstick/agent"
)

// State is what the credential store says about one connector.
type State string

const (
	// StateUnsigned: nothing is stored. The session will refuse to start.
	StateUnsigned State = "unsigned"
	// StateStatic: a plain value (a pasted token). Usable until it expires,
	// with nothing to renew it.
	StateStatic State = "static"
	// StateRefreshable: an OAuth credential that has time left.
	StateRefreshable State = "refreshable"
	// StateExpired: an OAuth credential whose access token has lapsed. The next
	// tool call refreshes it, so this is a description, not an error.
	StateExpired State = "expired"
)

// Status is one connector's binding, as the store sees it.
type Status struct {
	Name   string
	Type   string   // preset name, empty for an explicit mcp block
	Auth   AuthKind // how the token was meant to be acquired
	Secret string
	// Endpoint is the hosted URL; empty for a local (stdio) server.
	Endpoint string
	State    State
	// ExpiresAt and Refreshable are meaningful for a self-refreshing value.
	ExpiresAt   time.Time
	Refreshable bool
	// Remedy is the command that fixes StateUnsigned, when there is one.
	Remedy string
}

// SignedIn reports whether a session could start with this connector.
func (s Status) SignedIn() bool { return s.State != StateUnsigned }

// Stored is what the credential store holds, reduced to what a status needs.
//
// connector does not read the store — it is a contract package with no
// dependencies beyond the definition types — so the caller parses the value and
// passes this in. That is also what keeps this function pure and testable.
type Stored struct {
	// Present is false when nothing is stored under the connector's secret.
	Present bool
	// Refreshable means the value carries a refresh token.
	Refreshable bool
	// ExpiresAt is the access token's expiry; zero when the value has none.
	ExpiresAt time.Time
}

// Describe compares one declaration with what the store holds for it.
//
// now is passed in so "expires in 40 minutes" is testable.
func Describe(c agent.Connector, stored Stored, now time.Time) Status {
	st := Status{Name: c.Name, Type: c.Type, Auth: AuthToken, Secret: c.Secret}
	p, known := Preset{}, false
	if c.Type != "" {
		p, known = Lookup(c.Type)
		if known {
			st.Auth = effectiveAuth(p)
			st.Endpoint = p.Endpoint
		}
	}

	switch {
	case !stored.Present:
		st.State = StateUnsigned
		st.Remedy = signedInBy(c, known, p)
	case stored.Refreshable:
		st.Refreshable = true
		st.ExpiresAt = stored.ExpiresAt
		if !stored.ExpiresAt.IsZero() && now.After(stored.ExpiresAt) {
			st.State = StateExpired
		} else {
			st.State = StateRefreshable
		}
	default:
		st.State = StateStatic
	}
	return st
}

// effectiveAuth treats an unset Auth as a static token: a preset that does not
// say how it signs in is the overwhelming default, not an unknown.
func effectiveAuth(p Preset) AuthKind {
	if p.Auth == AuthOAuth {
		return AuthOAuth
	}
	return AuthToken
}

// signedInBy names the command that would sign this connector in.
func signedInBy(c agent.Connector, known bool, p Preset) string {
	if known && effectiveAuth(p) == AuthOAuth {
		return "lipstick connectors login " + c.Name
	}
	return "lipstick secrets set " + c.Secret
}
