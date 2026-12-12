package host

import (
	"context"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/protocol"
)

func req(id string) protocol.ApprovalRequestPayload {
	return protocol.ApprovalRequestPayload{ApprovalID: id, Kind: protocol.ApprovalCommandExecution, Title: "run"}
}

func TestBrokerResolveUnblocksHandler(t *testing.T) {
	b := NewBroker()
	got := make(chan protocol.ApprovalDecision, 1)

	go func() {
		got <- b.Handler(context.Background(), req("ap-1"))
	}()

	waitPending(t, b, 1)
	if err := b.Resolve(context.Background(), "s1", "ap-1", protocol.DecisionAllowSession, "user"); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-got:
		if d != protocol.DecisionAllowSession {
			t.Fatalf("decision = %q", d)
		}
	case <-time.After(time.Second):
		t.Fatal("handler did not unblock")
	}
	if b.Pending() != 0 {
		t.Fatalf("pending = %d", b.Pending())
	}
}

// A decision that arrives before the driver asks must not be lost: the UI can
// answer from a replayed event before the callback runs.
func TestBrokerRemembersEarlyDecision(t *testing.T) {
	b := NewBroker()
	if err := b.Resolve(context.Background(), "s1", "ap-early", protocol.DecisionDeny, "replay"); err != nil {
		t.Fatal(err)
	}
	if d := b.Handler(context.Background(), req("ap-early")); d != protocol.DecisionDeny {
		t.Fatalf("decision = %q, want deny", d)
	}
	// The remembered decision is consumed once. A second Handler call has
	// nothing remembered, so it waits for a human — use an already-canceled
	// context to observe that it did not silently replay the decision.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if d := b.Handler(canceled, req("ap-early")); d != protocol.DecisionCancel {
		t.Fatalf("second Handler = %q, want cancel (no remembered decision)", d)
	}
}

func TestBrokerCanceledContextCancels(t *testing.T) {
	b := NewBroker()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if d := b.Handler(ctx, req("ap-2")); d != protocol.DecisionCancel {
		t.Fatalf("decision = %q, want cancel", d)
	}
	if b.Pending() != 0 {
		t.Fatalf("pending = %d", b.Pending())
	}
}

func TestBrokerEmptyIDDenies(t *testing.T) {
	b := NewBroker()
	if d := b.Handler(context.Background(), protocol.ApprovalRequestPayload{}); d != protocol.DecisionDeny {
		t.Fatalf("decision = %q, want deny", d)
	}
}

func TestBrokerResolveIsIdempotent(t *testing.T) {
	b := NewBroker()
	for i := 0; i < 2; i++ {
		if err := b.Resolve(context.Background(), "s1", "ap-3", protocol.DecisionAllowOnce, ""); err != nil {
			t.Fatalf("resolve %d: %v", i, err)
		}
	}
}

func TestBrokerPrunesEarlyDecisions(t *testing.T) {
	b := NewBroker()
	b.maxDecided = 2
	for _, id := range []string{"a", "b", "c"} {
		_ = b.Resolve(context.Background(), "s1", id, protocol.DecisionDeny, "")
	}
	if len(b.decided) != 2 {
		t.Fatalf("decided = %d, want 2", len(b.decided))
	}
}

func waitPending(t *testing.T, b *Broker, want int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if b.Pending() == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("pending = %d, want %d", b.Pending(), want)
}
