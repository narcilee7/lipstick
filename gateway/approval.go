package gateway

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/protocol"
)

// Canonical interaction action ids. Adapters map their native controls to
// these; everything upstream speaks action ids, never platform payloads.
const (
	ActionApprovalAllow        = "approval:allow"
	ActionApprovalAllowOnce    = "approval:allow_once"
	ActionApprovalAllowSession = "approval:allow_session"
	ActionApprovalDeny         = "approval:deny"
	ActionApprovalCancel       = "approval:cancel"

	ActionPairingApprove = "pairing:approve"
	ActionPairingDeny    = "pairing:deny"
)

// DecisionFor maps a canonical action to the approval decision it carries.
func DecisionFor(action string) (protocol.ApprovalDecision, bool) {
	switch action {
	case ActionApprovalAllow:
		return protocol.DecisionAllow, true
	case ActionApprovalAllowOnce:
		return protocol.DecisionAllowOnce, true
	case ActionApprovalAllowSession:
		return protocol.DecisionAllowSession, true
	case ActionApprovalDeny:
		return protocol.DecisionDeny, true
	case ActionApprovalCancel:
		return protocol.DecisionCancel, true
	default:
		return "", false
	}
}

// pendingApproval tracks an unanswered approval so it can be timed out. The
// timeout is contract, not product polish: an approval with no deadline leaves
// a run blocked for days (the n8n lesson).
type pendingApproval struct {
	approvalID string
	sessionID  string
	addr       routeAddress
	deadline   time.Time
	messageRef string // adapter message id, for in-place resolution
}

// approvalBook is the in-flight approval table.
type approvalBook struct {
	mu     sync.Mutex
	byID   map[string]*pendingApproval
	now    func() time.Time
	onAuto func(ctx context.Context, p *pendingApproval)
}

func newApprovalBook(now func() time.Time) *approvalBook {
	return &approvalBook{byID: make(map[string]*pendingApproval), now: now}
}

func (b *approvalBook) put(p *pendingApproval) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.byID[p.approvalID] = p
}

func (b *approvalBook) get(approvalID string) (*pendingApproval, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.byID[approvalID]
	return p, ok
}

func (b *approvalBook) remove(approvalID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.byID, approvalID)
}

func (b *approvalBook) len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.byID)
}

func (b *approvalBook) blockedSessions() map[string]bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]bool)
	for _, p := range b.byID {
		if p.sessionID != "" {
			out[p.sessionID] = true
		}
	}
	return out
}

// Sweep auto-decides approvals past their deadline and reports how many were
// settled that way.
func (b *approvalBook) Sweep(ctx context.Context) int {
	now := b.now()
	b.mu.Lock()
	var expired []*pendingApproval
	for id, p := range b.byID {
		if !now.Before(p.deadline) {
			expired = append(expired, p)
			delete(b.byID, id)
		}
	}
	b.mu.Unlock()
	for _, p := range expired {
		if b.onAuto != nil {
			b.onAuto(ctx, p)
		}
	}
	return len(expired)
}

// textOutboundFor builds a text-only outbound; DispatchEvent overwrites the
// address once the route is known.
func textOutboundFor(text string) channel.Outbound {
	return channel.Outbound{Blocks: []protocol.Block{{Type: protocol.BlockText, Text: text}}}
}

// approvalPrompt renders an approval for a channel: a control-bearing message
// when the channel can render buttons, plain text with actionable ids when it
// cannot. Degradation happens here, once, instead of per adapter.
func approvalPrompt(p protocol.ApprovalRequestPayload, caps channel.Capabilities) channel.Outbound {
	body := p.Title
	if body == "" {
		body = string(p.Kind)
	}
	text := fmt.Sprintf("Approval required (%s)\n%s\nid: %s", p.Kind, body, p.ApprovalID)
	if len(p.Detail) > 0 {
		text += "\n" + string(p.Detail)
	}
	out := channel.Outbound{Blocks: []protocol.Block{{Type: protocol.BlockText, Text: text}}}
	if caps.InteractiveComponents {
		out.Controls = []channel.Control{
			{Action: ActionApprovalAllow, Label: "Allow", Ref: p.ApprovalID, Style: channel.StylePrimary},
			{Action: ActionApprovalDeny, Label: "Deny", Ref: p.ApprovalID, Style: channel.StyleDanger},
		}
		return out
	}
	// Text-only path: the reply grammar is the UI.
	out.Blocks[0].Text += fmt.Sprintf("\n\nReply: \"allow %s\" or \"deny %s\"", p.ApprovalID, p.ApprovalID)
	return out
}

// ParseDecisionText reads the text-only approval grammar: "allow ap-1",
// "deny ap-1", "allow_once ap-1", "allow_session ap-1", "cancel ap-1".
func ParseDecisionText(text string) (action, ref string, ok bool) {
	fields := strings.Fields(text)
	if len(fields) != 2 {
		return "", "", false
	}
	verb := strings.ToLower(fields[0])
	switch verb {
	case "allow":
		return ActionApprovalAllow, fields[1], true
	case "allow_once":
		return ActionApprovalAllowOnce, fields[1], true
	case "allow_session":
		return ActionApprovalAllowSession, fields[1], true
	case "deny":
		return ActionApprovalDeny, fields[1], true
	case "cancel":
		return ActionApprovalCancel, fields[1], true
	default:
		return "", "", false
	}
}

// resolutionText is the message that closes the loop after a decision.
func resolutionText(approvalID string, decision protocol.ApprovalDecision, reason string) string {
	verb := "Denied"
	switch decision {
	case protocol.DecisionAllow, protocol.DecisionAllowOnce, protocol.DecisionAllowSession:
		verb = "Approved"
	case protocol.DecisionCancel:
		verb = "Canceled"
	}
	s := fmt.Sprintf("%s %s", verb, approvalID)
	if reason != "" {
		s += " (" + reason + ")"
	}
	return s
}
