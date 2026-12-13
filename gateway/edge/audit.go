package edge

import (
	"context"

	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/redact"
	"github.com/lipstick-dev/lipstick/storage"
)

// Audit kinds.
const (
	KindInbound  = "inbound"
	KindOutbound = "outbound"
	KindAuthn    = "authn"
	KindAuthz    = "authz"
	KindPairing  = "pairing"
)

// AuditEntry is one governance-relevant record: who said what to whom, and
// what the edge decided.
type AuditEntry struct {
	Kind      string
	Principal string
	Channel   string
	Surface   string
	Outcome   string
	Detail    string
}

// Auditor records edge decisions. Implementations must not block the caller
// meaningfully: audit is on the hot path of every message.
type Auditor interface {
	Record(ctx context.Context, e AuditEntry)
}

// AuditorFunc adapts a function to Auditor.
type AuditorFunc func(ctx context.Context, e AuditEntry)

// Record implements Auditor.
func (f AuditorFunc) Record(ctx context.Context, e AuditEntry) { f(ctx, e) }

// MultiAuditor fans records out to every auditor.
func MultiAuditor(auditors ...Auditor) Auditor {
	return AuditorFunc(func(ctx context.Context, e AuditEntry) {
		for _, a := range auditors {
			if a != nil {
				a.Record(ctx, e)
			}
		}
	})
}

// NewEventLogAuditor records gateway audit entries into the session event log
// under a dedicated audit session, which is what makes "all inbound and
// outbound I/O is recorded" true rather than aspirational.
//
// The audit session is its own stream so that replaying an agent session never
// replays governance records, and vice versa.
// AuditorOption adjusts an auditor.
type AuditorOption func(*eventLogAuditor)

// WithRedactor removes known secret values from audit entries before they are
// written. An inbound chat message is exactly where a person pastes a password,
// and the audit trail is the last place it should sit in plaintext.
func WithRedactor(r *redact.Redactor) AuditorOption {
	return func(a *eventLogAuditor) { a.redactor = r }
}

type eventLogAuditor struct {
	log       storage.EventLog
	sessionID string
	redactor  *redact.Redactor
}

func NewEventLogAuditor(log storage.EventLog, sessionID string, opts ...AuditorOption) Auditor {
	a := &eventLogAuditor{log: log, sessionID: sessionID}
	for _, opt := range opts {
		opt(a)
	}
	return a
}

func (a *eventLogAuditor) Record(ctx context.Context, e AuditEntry) {
	ev := protocol.Event{
		SessionID: a.sessionID,
		Type:      protocol.EventAudit,
		Payload: protocol.AuditPayload{
			Kind:      e.Kind,
			Principal: e.Principal,
			Channel:   e.Channel,
			Surface:   e.Surface,
			Outcome:   e.Outcome,
			Detail:    e.Detail,
		},
	}
	if a.redactor != nil {
		ev = a.redactor.Event(ev)
	}
	_, _ = a.log.Append(ctx, a.sessionID, ev)
}

// audit records if an auditor is configured.
func (g *Guard) audit(ctx context.Context, kind, principal, chanName, outcome, detail string) {
	if g.cfg.Auditor == nil {
		return
	}
	g.cfg.Auditor.Record(ctx, AuditEntry{
		Kind:      kind,
		Principal: principal,
		Channel:   chanName,
		Outcome:   outcome,
		Detail:    detail,
	})
}
