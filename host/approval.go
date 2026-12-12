package host

import (
	"context"
	"sync"

	"github.com/lipstick-dev/lipstick/protocol"
)

// Broker turns the drivers' synchronous approval callback into something a UI
// can answer asynchronously.
//
// Drivers that intercept approvals call Handler on their read loop (or on a
// goroutine right after publishing the request, as Codex does) and block until
// a decision exists. The UI learns about the request from the already-published
// approval_request event and calls Resolve when the user answers. Neither side
// knows about the other.
//
// A decision may arrive before Handler registers (a fast UI, or a replaying
// consumer); such decisions are remembered, so Resolve is never lost to a race.
type Broker struct {
	mu      sync.Mutex
	pending map[string]chan protocol.ApprovalDecision
	decided map[string]protocol.ApprovalDecision
	order   []string

	// maxDecided bounds the early-decision memory. Entries that no driver
	// ever asks about are dropped oldest-first.
	maxDecided int
}

// NewBroker builds an empty broker.
func NewBroker() *Broker {
	return &Broker{
		pending:    make(map[string]chan protocol.ApprovalDecision),
		decided:    make(map[string]protocol.ApprovalDecision),
		maxDecided: 128,
	}
}

// Handler is the callback handed to drivers that intercept approvals. It
// blocks until Resolve answers or ctx ends (a canceled run cancels the
// approval). A request without an id is denied: there is nothing to correlate
// a later decision with.
func (b *Broker) Handler(ctx context.Context, req protocol.ApprovalRequestPayload) protocol.ApprovalDecision {
	if req.ApprovalID == "" {
		return protocol.DecisionDeny
	}

	ch := make(chan protocol.ApprovalDecision, 1)
	b.mu.Lock()
	if d, ok := b.decided[req.ApprovalID]; ok {
		delete(b.decided, req.ApprovalID)
		b.mu.Unlock()
		return d
	}
	b.pending[req.ApprovalID] = ch
	b.mu.Unlock()

	select {
	case d := <-ch:
		return d
	case <-ctx.Done():
		b.mu.Lock()
		if cur, ok := b.pending[req.ApprovalID]; ok && cur == ch {
			delete(b.pending, req.ApprovalID)
		}
		b.mu.Unlock()
		return protocol.DecisionCancel
	}
}

// Resolve answers an approval. It is idempotent: a decision for an approval
// that is already gone (resolved twice, answered early, or auto-decided by the
// driver) is accepted, not reported as an error. Returning an error there
// would make the UI roll back a decision the host has already honored.
func (b *Broker) Resolve(_ context.Context, _, approvalID string, decision protocol.ApprovalDecision, _ string) error {
	if approvalID == "" {
		return nil
	}

	b.mu.Lock()
	if ch, ok := b.pending[approvalID]; ok {
		delete(b.pending, approvalID)
		b.mu.Unlock()
		ch <- decision
		return nil
	}
	b.decided[approvalID] = decision
	b.order = append(b.order, approvalID)
	for len(b.order) > b.maxDecided {
		oldest := b.order[0]
		b.order = b.order[1:]
		delete(b.decided, oldest)
	}
	b.mu.Unlock()
	return nil
}

// Pending reports how many approvals are waiting on a human.
func (b *Broker) Pending() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending)
}
