// Package fake provides an in-process channel adapter with scripted inbound
// traffic and recorded outbound traffic. It is the conformance target for the
// channel contract and the stand-in for real adapters in gateway tests.
package fake

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/lipstick-dev/lipstick/channel"
)

// Options configure the fake adapter. Zero Caps means a text-only channel
// that cannot push proactively, which is the weakest useful configuration.
type Options struct {
	Name      string
	Version   string
	Transport channel.Transport
	Caps      channel.Capabilities
	// OutboxSize bounds the inbound queue; 0 uses 16.
	OutboxSize int
}

// Channel is a scripted channel.Adapter.
type Channel struct {
	info channel.ChannelInfo

	mu     sync.Mutex
	sent   []channel.Outbound
	tokens map[string]string // token -> action
	acks   []channel.InteractionAck
	inbox  chan channel.Inbound
	ready  chan struct{}
	once   sync.Once
	done   chan struct{}
	stop   sync.Once
}

var _ channel.Channel = (*Channel)(nil)

// AllCaps is a channel that can do everything, for gateway tests.
func AllCaps() channel.Capabilities {
	return channel.Capabilities{ProactivePush: true, InteractiveComponents: true, StoreAndForward: true}
}

// New returns a fake adapter. Defaults: name "fake", polling transport.
func New(opts Options) *Channel {
	if opts.Name == "" {
		opts.Name = "fake"
	}
	if opts.Version == "" {
		opts.Version = "0.0.0-fake"
	}
	if opts.Transport == "" {
		opts.Transport = channel.TransportPolling
	}
	if opts.OutboxSize <= 0 {
		opts.OutboxSize = 16
	}
	return &Channel{
		info: channel.ChannelInfo{
			Name:      opts.Name,
			Version:   opts.Version,
			Transport: opts.Transport,
			Caps:      opts.Caps,
		},
		tokens: make(map[string]string),
		inbox:  make(chan channel.Inbound, opts.OutboxSize),
		ready:  make(chan struct{}),
		done:   make(chan struct{}),
	}
}

// Info implements channel.Channel.
func (c *Channel) Info() channel.ChannelInfo { return c.info }

// Run implements channel.Channel: it drains the scripted inbox until ctx is
// canceled.
func (c *Channel) Run(ctx context.Context, h channel.InboundHandler) error {
	c.once.Do(func() { close(c.ready) })
	defer c.stop.Do(func() { close(c.done) })
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case in := <-c.inbox:
			if err := h.HandleInbound(ctx, in); err != nil {
				return err
			}
		}
	}
}

// Send implements channel.Channel. Unsupported optional fields are stripped,
// never rejected: that is the degradation rule the conformance suite asserts.
func (c *Channel) Send(_ context.Context, out channel.Outbound) (channel.Delivery, error) {
	if !c.info.Caps.InteractiveComponents {
		out.Controls = nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, out)
	return channel.Delivery{
		MessageID: fmt.Sprintf("%s-%d", c.info.Name, len(c.sent)),
		Mode:      channel.Delivered,
	}, nil
}

// AckInteraction implements channel.Channel. Only tokens registered through
// AllowInteraction are accepted.
func (c *Channel) AckInteraction(_ context.Context, ack channel.InteractionAck) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.tokens[ack.Token]; !ok {
		return channel.ErrInteractionExpired
	}
	delete(c.tokens, ack.Token)
	c.acks = append(c.acks, ack)
	return nil
}

// WaitReady blocks until Run has started. Conformance and gateway tests use
// it to avoid racing the inbound loop.
func (c *Channel) WaitReady(t time.Duration) bool {
	select {
	case <-c.ready:
		return true
	case <-time.After(t):
		return false
	}
}

// Deliver injects an inbound message. It blocks until the Run loop takes it,
// returning channel.ErrClosed if the loop has already stopped.
func (c *Channel) Deliver(in channel.Inbound) error {
	select {
	case <-c.done:
		return channel.ErrClosed
	default:
	}
	select {
	case c.inbox <- in:
		// The loop may have stopped between the two selects; a buffered
		// message nobody will read is lost, so report it as closed.
		select {
		case <-c.done:
			return channel.ErrClosed
		default:
			return nil
		}
	case <-c.done:
		return channel.ErrClosed
	}
}

// Sent returns a copy of the recorded outbound messages.
func (c *Channel) Sent() []channel.Outbound {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]channel.Outbound, len(c.sent))
	copy(out, c.sent)
	return out
}

// Acks returns a copy of the accepted interaction acks.
func (c *Channel) Acks() []channel.InteractionAck {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]channel.InteractionAck, len(c.acks))
	copy(out, c.acks)
	return out
}

// AllowInteraction registers a callback token so AckInteraction accepts it.
func (c *Channel) AllowInteraction(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokens[token] = "allow"
}
