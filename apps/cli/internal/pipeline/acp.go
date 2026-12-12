// Package pipeline is the composition layer: definition → projection → host
// session. This file binds it to the ACP ingress, which is deliberate — the
// transport shim (gateway/acp) knows nothing about definitions or harnesses,
// and the composition layer knows nothing about ACP.
package pipeline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"

	"github.com/lipstick-dev/lipstick/gateway/acp"
	"github.com/lipstick-dev/lipstick/protocol"
)

// ACPSessions adapts the pipeline to gateway/acp.Host.
//
// Each ACP session gets its own pipeline session (own harness process, own
// workspace), because an ACP client expects `session/new` to be independent. The
// adapter owns the event fan-in so the ingress still sees one stream.
type ACPSessions struct {
	base    Options
	prep    *Prepared
	version string

	mu       sync.Mutex
	sessions map[string]*Session
	merged   chan protocol.Event
	closed   bool
}

// NewACPSessions prepares the definition once and reuses it for every session.
//
// Preparation is the expensive, side-effect-free half (load definition, bind
// resources); starting a session is the side-effecting half and happens per
// `session/new`.
func NewACPSessions(ctx context.Context, base Options, version string) (*ACPSessions, error) {
	prep, err := Prepare(base)
	if err != nil {
		return nil, err
	}
	return &ACPSessions{
		base:     base,
		prep:     prep,
		version:  version,
		sessions: make(map[string]*Session),
		merged:   make(chan protocol.Event, 256),
	}, nil
}

var _ acp.Host = (*ACPSessions)(nil)

// OpenSession implements acp.Host.
func (a *ACPSessions) OpenSession(ctx context.Context, spec acp.SessionSpec) (string, error) {
	opts := a.base
	opts.Version = a.version
	// The ACP client decides where the agent works; that wins over the
	// definition's default workspace.
	if spec.Cwd != "" {
		opts.Workspace = spec.Cwd
	}
	opts.SessionID = newACPID()

	sess, err := Start(ctx, a.prep, opts)
	if err != nil {
		return "", err
	}

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_ = sess.Close(context.Background())
		return "", fmt.Errorf("acp: adapter closed")
	}
	a.sessions[sess.ID] = sess
	a.mu.Unlock()

	go a.forward(sess)
	return sess.ID, nil
}

// forward copies one session's events into the merged stream, stamping the
// session id so the ingress can filter.
func (a *ACPSessions) forward(sess *Session) {
	for ev := range sess.Events {
		if ev.SessionID == "" {
			ev.SessionID = sess.ID
		}
		// Blocking is correct here: the ingress is the only consumer, and
		// dropping would lose approvals. A client that stops reading will
		// eventually see its session end instead of a silent gap.
		a.merged <- ev
	}
}

// Submit implements acp.Host.
func (a *ACPSessions) Submit(ctx context.Context, sessionID string, in protocol.Input) error {
	sess := a.session(sessionID)
	if sess == nil {
		return fmt.Errorf("acp: unknown session %q", sessionID)
	}
	return sess.Submit(ctx, in)
}

// Cancel implements acp.Host.
func (a *ACPSessions) Cancel(ctx context.Context, sessionID string) error {
	sess := a.session(sessionID)
	if sess == nil {
		return fmt.Errorf("acp: unknown session %q", sessionID)
	}
	return sess.Interrupt(ctx)
}

// Resolve implements acp.Host.
func (a *ACPSessions) Resolve(ctx context.Context, sessionID, approvalID string, decision protocol.ApprovalDecision, reason string) error {
	sess := a.session(sessionID)
	if sess == nil {
		return fmt.Errorf("acp: unknown session %q", sessionID)
	}
	return sess.Resolve(ctx, approvalID, decision, reason)
}

// ListSessions implements acp.Host.
func (a *ACPSessions) ListSessions(_ context.Context) ([]acp.SessionInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]acp.SessionInfo, 0, len(a.sessions))
	for id, sess := range a.sessions {
		cwd := ""
		if sess != nil {
			cwd = sess.workspace
		}
		out = append(out, acp.SessionInfo{SessionID: id, Cwd: cwd, Title: id})
	}
	return out, nil
}

// Subscribe implements acp.Host.
func (a *ACPSessions) Subscribe() (<-chan protocol.Event, func()) {
	return a.merged, func() {}
}

// Close ends every session.
func (a *ACPSessions) Close(ctx context.Context) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	sessions := make([]*Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		sessions = append(sessions, s)
	}
	a.sessions = nil
	a.mu.Unlock()

	var first error
	for _, s := range sessions {
		if err := s.Close(ctx); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (a *ACPSessions) session(id string) *Session {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[id]
}

// newACPID keeps lipstick session ids distinct from ACP's own registry so a
// client that reconnects with an old id cannot collide by accident.
func newACPID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "acp-fallback"
	}
	return "acp-" + hex.EncodeToString(b[:])
}
