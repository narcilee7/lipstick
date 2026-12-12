package edge

import (
	"context"

	"github.com/lipstick-dev/lipstick/protocol"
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
func NewEventLogAuditor(log storage.EventLog, sessionID string) Auditor {
	return AuditorFunc(func(ctx context.Context, e AuditEntry) {
		_, _ = log.Append(ctx, sessionID, protocol.Event{
			SessionID: sessionID,
			Type:      protocol.EventAudit,
			Payload: protocol.AuditPayload{
				Kind:      e.Kind,
				Principal: e.Principal,
				Channel:   e.Channel,
				Surface:   e.Surface,
				Outcome:   e.Outcome,
				Detail:    e.Detail,
			},
		})
	})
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
