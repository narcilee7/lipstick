// Package policy is the deterministic approval layer: it turns a definition's
// posture and allow/deny rules into a decision before any human is involved.
//
// Ordering follows the architecture (§7): rules first (deny beats allow), then
// the definition's mode, then escalation to a human. Surfaces (terminal, IM,
// HTTP) are only the escalation channel; they no longer each re-implement the
// policy (ADR-0027).
//
// The engine never blocks on its own: Escalate is injected, and a missing
// escalation path denies. Silence is not consent.
package policy

import (
	"context"
	"strings"

	"github.com/lipstick-dev/lipstick/protocol"
)

// Mode is the definition-level posture, matching agent.ApprovalsMode values.
type Mode string

const (
	// Ask escalates unmatched actions to a human.
	Ask Mode = "ask"
	// Allow lets unmatched actions run, recording the outcome only.
	Allow Mode = "allow"
	// Deny refuses unmatched actions without asking.
	Deny Mode = "deny"
)

// Request is what the decision is about. Title is the command line or tool
// title a human would see; Tool is the capability name when known.
type Request struct {
	SessionID string
	// ApprovalID is the driver's correlation id. Escalation needs it to wait
	// for the surface's answer.
	ApprovalID string
	Tool       string
	Title      string
	Kind       protocol.ApprovalKind
	Detail     []byte
}

// Rule is one deterministic match. Empty fields match anything; a rule with
// both fields empty is invalid input and is ignored.
type Rule struct {
	Tool        string
	TitlePrefix string
	Decision    protocol.ApprovalDecision
}

// Engine decides approvals.
type Engine struct {
	Mode  Mode
	Rules []Rule
	// Escalate asks a human. nil means "no one can answer" and the request is
	// denied.
	Escalate func(ctx context.Context, req Request) protocol.ApprovalDecision
}

// New builds an engine. An unknown mode is treated as Ask: failing closed is
// the only safe interpretation of a typo.
func New(mode Mode, rules []Rule) *Engine {
	switch mode {
	case Allow, Deny, Ask:
	default:
		mode = Ask
	}
	return &Engine{Mode: mode, Rules: rules}
}

// Decide applies rules, then mode, then escalation.
func (e *Engine) Decide(ctx context.Context, req Request) protocol.ApprovalDecision {
	if e == nil {
		return protocol.DecisionDeny
	}
	if e.match(req, protocol.DecisionDeny) {
		return protocol.DecisionDeny
	}
	if d, ok := e.firstAllow(req); ok {
		return d
	}
	switch e.Mode {
	case Allow:
		return protocol.DecisionAllowOnce
	case Deny:
		return protocol.DecisionDeny
	}
	if e.Escalate == nil {
		return protocol.DecisionDeny
	}
	return e.Escalate(ctx, req)
}

// match reports whether any deny rule matches. Deny is checked before allow so
// an allowlist cannot widen a blocklist.
func (e *Engine) match(req Request, decision protocol.ApprovalDecision) bool {
	for _, r := range e.Rules {
		if r.Decision == decision && ruleMatches(r, req) {
			return true
		}
	}
	return false
}

// firstAllow returns the first matching allow rule's decision.
func (e *Engine) firstAllow(req Request) (protocol.ApprovalDecision, bool) {
	for _, r := range e.Rules {
		if r.Decision != protocol.DecisionDeny && ruleMatches(r, req) {
			return r.Decision, true
		}
	}
	return "", false
}

func ruleMatches(r Rule, req Request) bool {
	if r.Tool == "" && r.TitlePrefix == "" {
		return false
	}
	if r.Tool != "" && !strings.EqualFold(r.Tool, req.Tool) {
		return false
	}
	if r.TitlePrefix != "" && !strings.HasPrefix(strings.TrimSpace(req.Title), r.TitlePrefix) {
		return false
	}
	return true
}
