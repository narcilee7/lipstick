package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/storage"
)

// SessionKey derives the deterministic key for a conversation place. It is
// derived, never assigned: the same surface always produces the same key, so a
// restarted daemon routes a reply to the same session without a lookup table.
//
//	agentInstance "main" + telegram + dm/42  ->  "main::telegram:dm:42"
func SessionKey(agentInstance, chanName string, s channel.Surface) string {
	return agentInstance + "::" + chanName + ":" + s.String()
}

// Router is the address book. It resolves a session key to a session,
// creating the session on first contact from that surface. Inbound routing and
// outbound addressing read the same rows, which is why a reply can never land
// in a different conversation than the one it came from.
type Router struct {
	registry storage.Store
	now      func() time.Time
	newID    func() string
	models   ModelResolver
}

// ModelPreference is the model a new session should run on. Provider and Model
// are opaque strings passed to the harness; an empty preference means "use the
// harness default".
//
// lipstick does not know model catalogs, prices, or fallbacks. It records the
// decision at session creation and hands it to the binder — proxying model
// traffic is explicitly out of scope (architecture §3.3).
type ModelPreference struct {
	Provider string
	Model    string
}

// ModelResolver decides the model for a session from the conversation place it
// started in. Per-channel model routing (fast model on a phone, strong model on
// a desktop) is the motivating case.
type ModelResolver interface {
	ResolveModel(ctx context.Context, chanName string, s channel.Surface) (ModelPreference, bool)
}

// ModelResolverFunc adapts a function to ModelResolver.
type ModelResolverFunc func(ctx context.Context, chanName string, s channel.Surface) (ModelPreference, bool)

// ResolveModel implements ModelResolver.
func (f ModelResolverFunc) ResolveModel(ctx context.Context, chanName string, s channel.Surface) (ModelPreference, bool) {
	return f(ctx, chanName, s)
}

// RouterOption configures a Router.
type RouterOption func(*Router)

// WithModelResolver installs the per-channel model policy.
func WithModelResolver(m ModelResolver) RouterOption { return func(r *Router) { r.models = m } }

// WithClock injects time for tests.
func WithClock(now func() time.Time) RouterOption { return func(r *Router) { r.now = now } }

// WithSessionIDFunc injects session id generation for tests.
func WithSessionIDFunc(f func() string) RouterOption { return func(r *Router) { r.newID = f } }

// NewRouter builds a Router over a registry.
func NewRouter(reg storage.Store, opts ...RouterOption) *Router {
	r := &Router{registry: reg, now: time.Now, newID: newSessionID}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Resolve returns the route for an inbound message, creating a session and a
// route row on first contact. created reports whether this call made them.
func (r *Router) Resolve(ctx context.Context, agentInstance string, in channel.Inbound) (storage.RouteRecord, bool, error) {
	key := SessionKey(agentInstance, in.Channel, in.Surface)
	route, err := r.registry.Routes().Get(ctx, key)
	if err == nil {
		return route, false, nil
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return storage.RouteRecord{}, false, err
	}

	now := r.now()
	var pref ModelPreference
	if r.models != nil {
		pref, _ = r.models.ResolveModel(ctx, in.Channel, in.Surface)
	}
	route = storage.RouteRecord{
		SessionKey:      key,
		AgentInstanceID: agentInstance,
		Channel:         in.Channel,
		SurfaceKind:     string(in.Surface.Kind),
		SurfaceID:       in.Surface.ID,
		SessionID:       r.newID(),
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	// One unit: a session without its route is unreachable, and a route
	// without its session is a dangling address.
	err = r.registry.WithTx(ctx, func(tx storage.Tx) error {
		if uerr := tx.Sessions().Upsert(ctx, storage.SessionRecord{
			ID:              route.SessionID,
			AgentInstanceID: agentInstance,
			Name:            key,
			Provider:        pref.Provider,
			Model:           pref.Model,
			CreatedAt:       now,
			UpdatedAt:       now,
		}); uerr != nil {
			return uerr
		}
		return tx.Routes().Put(ctx, route)
	})
	if err != nil {
		return storage.RouteRecord{}, false, err
	}
	return route, true, nil
}

// Lookup returns the live route for a conversation place.
func (r *Router) Lookup(ctx context.Context, agentInstance string, in channel.Inbound) (storage.RouteRecord, error) {
	return r.registry.Routes().Get(ctx, SessionKey(agentInstance, in.Channel, in.Surface))
}

// Address is the outbound direction: which conversation a session answers in.
func (r *Router) Address(ctx context.Context, sessionID string) (storage.RouteRecord, error) {
	return r.registry.Routes().BySession(ctx, sessionID)
}

func newSessionID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is unrecoverable; a timestamp keeps ids unique
		// enough to fail loudly at the storage layer instead of panicking.
		return fmt.Sprintf("s-%d", time.Now().UnixNano())
	}
	return "s-" + hex.EncodeToString(b[:])
}
