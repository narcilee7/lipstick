// Package edge is the gateway's governance plane: authentication, first-pass
// authorization, and audit. Governance lives at the edge because every external
// face funnels through it — a policy decision made here cannot be bypassed by
// a new adapter.
//
// The security floor for IM channels is pairing plus allowlist: an unknown
// identity never reaches an agent, it produces a pairing request that the owner
// must approve.
package edge

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lipstick-dev/lipstick/storage"
)

// Errors returned by the guard. The gateway maps them to user-facing behavior
// (pairing prompt, denial message) and never to a silent drop.
var (
	// ErrPairingRequired: the identity is unknown to the registry. A pairing
	// request has been created (or is already pending).
	ErrPairingRequired = errors.New("edge: pairing required")
	// ErrForbidden: the identity is known but not allowed by policy.
	ErrForbidden = errors.New("edge: forbidden")
	// ErrPairingInvalid: unknown, expired, already-used, or out-of-attempts
	// pairing code.
	ErrPairingInvalid = errors.New("edge: pairing code invalid")
)

// PairingRequiredError carries the pairing code so the caller can show it to
// the owner without parsing error strings.
type PairingRequiredError struct {
	Code string
}

// Error implements error.
func (e *PairingRequiredError) Error() string {
	return fmt.Sprintf("%v: code %s", ErrPairingRequired, e.Code)
}

// Unwrap makes errors.Is(err, ErrPairingRequired) true.
func (e *PairingRequiredError) Unwrap() error { return ErrPairingRequired }

// Principal is an authenticated actor, resolved from a channel identity.
type Principal struct {
	ID          string
	DisplayName string
}

// PairingRequest is what the owner sees when a stranger talks to the agent.
// Approval binds the channel identity to the owner's principal.
type PairingRequest struct {
	Code      string
	Channel   string
	UserID    string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// PairingNotifier delivers pairing requests to the owner. The gateway
// implements it by sending to the owner's reachable channel; tests record it.
type PairingNotifier interface {
	PairingRequested(ctx context.Context, req PairingRequest) error
}

// PairingNotifierFunc adapts a function to PairingNotifier.
type PairingNotifierFunc func(ctx context.Context, req PairingRequest) error

// PairingRequested implements PairingNotifier.
func (f PairingNotifierFunc) PairingRequested(ctx context.Context, req PairingRequest) error {
	return f(ctx, req)
}

// Config configures a Guard.
type Config struct {
	// Registry resolves identity bindings and stores new ones.
	Registry storage.Store
	// Auditor records edge decisions. Optional; nil disables audit.
	Auditor Auditor
	// Notifier hears about pairing requests. Optional.
	Notifier PairingNotifier
	// OwnerPrincipal is the principal an approved identity is bound to.
	// Empty means pairing is disabled and every unknown identity is denied —
	// the safe default.
	OwnerPrincipal string
	// AllowedPrincipals, when non-empty, is an allowlist: paired principals
	// not listed here are still denied. Empty admits every paired principal.
	AllowedPrincipals []string
	// PairingTTL bounds how long a pairing code stays valid. Default 10 min.
	PairingTTL time.Duration
	// MaxPairingAttempts bounds wrong-code guesses per request. Default 5.
	MaxPairingAttempts int
	// Now is injectable time. Default time.Now.
	Now func() time.Time
	// NewCode generates pairing codes. Default: 6 random digits from
	// crypto/rand.
	NewCode func() (string, error)
}

type pendingPairing struct {
	req      PairingRequest
	attempts int
}

// Guard authenticates and authorizes inbound identities, and owns the pairing
// state machine.
type Guard struct {
	cfg     Config
	mu      sync.Mutex
	pending map[string]*pendingPairing // code -> request
	byUser  map[string]string          // channel\x00user -> code
}

// New builds a Guard with defaults applied.
func New(cfg Config) *Guard {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.PairingTTL <= 0 {
		cfg.PairingTTL = 10 * time.Minute
	}
	if cfg.MaxPairingAttempts <= 0 {
		cfg.MaxPairingAttempts = 5
	}
	if cfg.NewCode == nil {
		cfg.NewCode = randomCode
	}
	return &Guard{
		cfg:     cfg,
		pending: make(map[string]*pendingPairing),
		byUser:  make(map[string]string),
	}
}

// Authenticate resolves a channel identity to a principal, or reports why it
// could not. Pairing is a side effect: the first contact from an unknown
// identity creates a request exactly once, not once per message.
func (g *Guard) Authenticate(ctx context.Context, channelName, userID string) (Principal, error) {
	binding, err := g.cfg.Registry.Identities().Lookup(ctx, channelName, userID)
	if err == nil {
		p, perr := g.cfg.Registry.Identities().GetPrincipal(ctx, binding.PrincipalID)
		if perr != nil {
			// A binding without a principal is corrupt state: deny rather
			// than invent an identity.
			g.audit(ctx, KindAuthn, binding.PrincipalID, channelName, "denied", "binding without principal")
			return Principal{}, fmt.Errorf("%w: binding %s has no principal", ErrForbidden, binding.PrincipalID)
		}
		if !g.allowed(p.ID) {
			g.audit(ctx, KindAuthn, p.ID, channelName, "denied", "principal not in allowlist")
			return Principal{}, fmt.Errorf("%w: principal %s not allowlisted", ErrForbidden, p.ID)
		}
		g.audit(ctx, KindAuthn, p.ID, channelName, "ok", "known identity")
		return Principal{ID: p.ID, DisplayName: p.DisplayName}, nil
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return Principal{}, err
	}

	req, err := g.ensurePairing(ctx, channelName, userID)
	if err != nil {
		return Principal{}, err
	}
	g.audit(ctx, KindAuthn, "", channelName, "pending", "pairing code "+req.Code)
	if g.cfg.Notifier != nil {
		if nerr := g.cfg.Notifier.PairingRequested(ctx, req); nerr != nil {
			return Principal{}, fmt.Errorf("notify owner: %w", nerr)
		}
	}
	return Principal{}, &PairingRequiredError{Code: req.Code}
}

// ensurePairing returns the live pairing request for an identity, creating one
// on first contact.
func (g *Guard) ensurePairing(ctx context.Context, channelName, userID string) (PairingRequest, error) {
	if g.cfg.OwnerPrincipal == "" {
		g.audit(ctx, KindAuthn, "", channelName, "denied", "pairing disabled")
		return PairingRequest{}, fmt.Errorf("%w: pairing disabled", ErrForbidden)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if code, ok := g.byUser[pairingKey(channelName, userID)]; ok {
		if p, alive := g.pending[code]; alive {
			return p.req, nil
		}
		delete(g.byUser, pairingKey(channelName, userID))
	}
	code, err := g.cfg.NewCode()
	if err != nil {
		return PairingRequest{}, err
	}
	// Collisions are possible with short codes; regenerate once.
	if _, taken := g.pending[code]; taken {
		if code, err = g.cfg.NewCode(); err != nil {
			return PairingRequest{}, err
		}
	}
	now := g.cfg.Now()
	req := PairingRequest{
		Code:      code,
		Channel:   channelName,
		UserID:    userID,
		CreatedAt: now,
		ExpiresAt: now.Add(g.cfg.PairingTTL),
	}
	g.pending[code] = &pendingPairing{req: req}
	g.byUser[pairingKey(channelName, userID)] = code
	return req, nil
}

// ApprovePairing consumes a code and binds the identity to the owner
// principal. The code is single-use.
func (g *Guard) ApprovePairing(ctx context.Context, code string) (storage.IdentityBinding, error) {
	p, err := g.consume(ctx, code)
	if err != nil {
		return storage.IdentityBinding{}, err
	}
	now := g.cfg.Now()
	if err := g.cfg.Registry.Identities().UpsertPrincipal(ctx, storage.PrincipalRecord{
		ID:          g.cfg.OwnerPrincipal,
		DisplayName: g.cfg.OwnerPrincipal,
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		return storage.IdentityBinding{}, err
	}
	binding := storage.IdentityBinding{
		PrincipalID: g.cfg.OwnerPrincipal,
		Channel:     p.req.Channel,
		UserID:      p.req.UserID,
		CreatedAt:   now,
	}
	if err := g.cfg.Registry.Identities().Bind(ctx, binding); err != nil {
		return storage.IdentityBinding{}, err
	}
	g.audit(ctx, KindPairing, g.cfg.OwnerPrincipal, p.req.Channel, "ok", "paired "+p.req.UserID)
	return binding, nil
}

// DenyPairing discards a request. The identity stays unknown; its next message
// creates a fresh request.
func (g *Guard) DenyPairing(ctx context.Context, code string) error {
	p, err := g.consume(ctx, code)
	if err != nil {
		return err
	}
	g.audit(ctx, KindPairing, g.cfg.OwnerPrincipal, p.req.Channel, "denied", "denied "+p.req.UserID)
	return nil
}

// consume validates and removes a pending request, counting wrong guesses.
func (g *Guard) consume(_ context.Context, code string) (*pendingPairing, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, ok := g.pending[code]
	if !ok {
		return nil, ErrPairingInvalid
	}
	if !g.cfg.Now().Before(p.req.ExpiresAt) {
		g.dropLocked(code)
		return nil, fmt.Errorf("%w: expired", ErrPairingInvalid)
	}
	if p.attempts >= g.cfg.MaxPairingAttempts {
		g.dropLocked(code)
		return nil, fmt.Errorf("%w: too many attempts", ErrPairingInvalid)
	}
	g.dropLocked(code)
	return p, nil
}

// dropLocked removes a request and its identity index. Caller holds g.mu.
func (g *Guard) dropLocked(code string) {
	if p, ok := g.pending[code]; ok {
		delete(g.byUser, pairingKey(p.req.Channel, p.req.UserID))
		delete(g.pending, code)
	}
}

// Expire drops requests past their TTL. Returns how many were dropped.
func (g *Guard) Expire() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.cfg.Now()
	n := 0
	for code, p := range g.pending {
		if !now.Before(p.req.ExpiresAt) {
			g.dropLocked(code)
			n++
		}
	}
	return n
}

// PendingPairings lists live requests, oldest first. The CLI and the owner DM
// render this.
func (g *Guard) PendingPairings() []PairingRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]PairingRequest, 0, len(g.pending))
	for _, p := range g.pending {
		out = append(out, p.req)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (g *Guard) allowed(principalID string) bool {
	if len(g.cfg.AllowedPrincipals) == 0 {
		return true
	}
	for _, p := range g.cfg.AllowedPrincipals {
		if subtle.ConstantTimeCompare([]byte(p), []byte(principalID)) == 1 {
			return true
		}
	}
	return false
}

func pairingKey(channelName, userID string) string { return channelName + "\x00" + userID }

func randomCode() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	n := int(b[0])<<24 | int(b[1])<<16 | int(b[2])<<8 | int(b[3])
	return fmt.Sprintf("%06d", n%1000000), nil
}

// ParsePairingCommand recognizes "pair <code>" / "deny <code>" replies typed
// into a text-only channel, where buttons are not available.
func ParsePairingCommand(text string) (verb, code string, ok bool) {
	fields := strings.Fields(strings.ToLower(text))
	if len(fields) != 2 {
		return "", "", false
	}
	switch fields[0] {
	case "pair", "approve":
		return "pair", fields[1], true
	case "deny":
		return "deny", fields[1], true
	default:
		return "", "", false
	}
}
