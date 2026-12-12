package gateway

import (
	"context"
	"sync"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage"
)

// Outbox holds outbound messages for conversations whose channel cannot push
// right now. This is the store-and-forward half of the duplex contract: Rasa's
// formulation is that delivery "depends on whether the channel supports
// proactive notification" and otherwise degrades to "delivered at the user's
// next interaction". The queue is that degradation, made explicit.
type Outbox interface {
	// Enqueue stores a message for a session key. dropped reports how many
	// older messages had to be discarded to make room (0 unless the key is
	// over its bound).
	Enqueue(ctx context.Context, sessionKey string, out channel.Outbound) (dropped int, err error)
	// Drain removes and returns everything queued for a session key, oldest
	// first.
	Drain(ctx context.Context, sessionKey string) ([]channel.Outbound, error)
	// Len reports the depth for a session key.
	Len(ctx context.Context, sessionKey string) int
}

// MemoryOutbox is the in-process Outbox. Bounded per conversation with
// oldest-first eviction, mirroring the ephemeral backpressure rule: a stale
// notification is worth less than the newest one.
//
// The durable (SQLite) outbox lands with the daemon; the port exists now so
// that swap is invisible to the gateway.
type MemoryOutbox struct {
	mu        sync.Mutex
	maxPerKey int
	queues    map[string][]channel.Outbound
}

var _ Outbox = (*MemoryOutbox)(nil)

// NewMemoryOutbox builds an outbox with a per-conversation bound. maxPerKey
// <= 0 uses 100.
func NewMemoryOutbox(maxPerKey int) *MemoryOutbox {
	if maxPerKey <= 0 {
		maxPerKey = 100
	}
	return &MemoryOutbox{maxPerKey: maxPerKey, queues: make(map[string][]channel.Outbound)}
}

// Enqueue implements Outbox.
func (o *MemoryOutbox) Enqueue(_ context.Context, sessionKey string, out channel.Outbound) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	q := append(o.queues[sessionKey], out)
	dropped := 0
	if len(q) > o.maxPerKey {
		dropped = len(q) - o.maxPerKey
		q = append([]channel.Outbound(nil), q[dropped:]...)
	}
	o.queues[sessionKey] = q
	return dropped, nil
}

// Drain implements Outbox.
func (o *MemoryOutbox) Drain(_ context.Context, sessionKey string) ([]channel.Outbound, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	q := o.queues[sessionKey]
	if len(q) == 0 {
		return nil, nil
	}
	delete(o.queues, sessionKey)
	return q, nil
}

// Len implements Outbox.
func (o *MemoryOutbox) Len(_ context.Context, sessionKey string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.queues[sessionKey])
}

// routeAddress is everything needed to send one message to one conversation.
// It always carries the derived session key, so a held message is filed under
// exactly the key the inbound path will use to look for it.
type routeAddress struct {
	sessionKey string
	channel    string
	user       string
	surface    channel.Surface
}

// addressOfRoute builds the outbound address of a routed session.
func addressOfRoute(r storage.RouteRecord) routeAddress {
	return routeAddress{
		sessionKey: r.SessionKey,
		channel:    r.Channel,
		user:       peerOf(r.SurfaceKind, r.SurfaceID),
		surface:    channel.Surface{Kind: channel.SurfaceKind(r.SurfaceKind), ID: r.SurfaceID},
	}
}

// addressOfInbound builds the address of the sender before routing exists
// (rejections, pairing prompts). The session key is still derivable, which is
// what lets a queued rejection reach the user later.
func addressOfInbound(agentInstance string, in channel.Inbound) routeAddress {
	return routeAddress{
		sessionKey: SessionKey(agentInstance, in.Channel, in.Surface),
		channel:    in.Channel,
		user:       in.From.User,
		surface:    in.Surface,
	}
}

// peerOf is the user id a surface belongs to. DM and terminal surfaces are
// addressed by the peer's own id; a group is addressed by the group id, which
// is what the adapter expects either way.
func peerOf(_, surfaceID string) string { return surfaceID }

func textOutbound(addr routeAddress, text string) channel.Outbound {
	return channel.Outbound{
		To:      channel.Identity{Channel: addr.channel, User: addr.user},
		Surface: addr.surface,
		Blocks:  []protocol.Block{{Type: protocol.BlockText, Text: text}},
	}
}
