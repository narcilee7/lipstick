// Package conformance holds the shared behavior suite every channel adapter
// must pass. Real adapters (terminal, telegram, feishu) and the fake adapter
// run the same assertions, so capability degradation is proven once instead
// of re-argued per platform.
package conformance

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/protocol"
)

// Harness drives the adapter under test. Adapters that cannot be fed from
// outside the process do not implement the suite.
type Harness interface {
	// Deliver injects an inbound message into the adapter's Run loop.
	Deliver(t *testing.T, in channel.Inbound) error
	// Sent returns the outbound messages the adapter accepted.
	Sent(t *testing.T) []channel.Outbound
	// AllowInteraction registers a callback token the adapter will accept.
	AllowInteraction(t *testing.T, token string)
}

// Factory builds a fresh adapter plus its harness for one subtest.
type Factory func(t *testing.T) (channel.Channel, Harness)

// RunChannelSuite asserts the channel contract. Individual assertions are
// capability-gated: a text-only channel is expected to degrade, not to
// implement what it cannot do.
func RunChannelSuite(t *testing.T, newChannel Factory) {
	t.Helper()

	t.Run("info is well formed", func(t *testing.T) {
		ch, _ := newChannel(t)
		info := ch.Info()
		if info.Name == "" {
			t.Fatal("Info().Name is empty")
		}
		if info.Transport == "" {
			t.Fatal("Info().Transport is empty")
		}
		if info.Caps.StoreAndForward && !info.Caps.ProactivePush {
			// Not an error per se, but a channel that holds messages
			// without pushing is indistinguishable from queued delivery;
			// adapters should declare both.
			t.Log("channel declares StoreAndForward without ProactivePush")
		}
	})

	t.Run("run delivers inbound then stops on cancel", func(t *testing.T) {
		ch, h := newChannel(t)
		ctx, cancel := context.WithCancel(context.Background())
		got := make(chan channel.Inbound, 4)
		runErr := make(chan error, 1)
		go func() {
			runErr <- ch.Run(ctx, channel.InboundHandlerFunc(func(_ context.Context, in channel.Inbound) error {
				got <- in
				return nil
			}))
		}()

		in := textInbound(ch.Info().Name, "hello")
		if err := h.Deliver(t, in); err != nil {
			t.Fatalf("deliver: %v", err)
		}
		select {
		case recv := <-got:
			if recv.Text() != "hello" {
				t.Fatalf("inbound text = %q, want hello", recv.Text())
			}
			if recv.Channel != ch.Info().Name {
				t.Fatalf("inbound channel = %q, want %q", recv.Channel, ch.Info().Name)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("handler never received the inbound message")
		}

		cancel()
		select {
		case err := <-runErr:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatalf("Run returned %v after cancel, want nil or ctx.Err", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return after ctx cancel")
		}
	})

	t.Run("send preserves blocks and reports delivery", func(t *testing.T) {
		ch, h := newChannel(t)
		out := channel.Outbound{
			To:      channel.Identity{Channel: ch.Info().Name, User: "u1"},
			Surface: channel.Surface{Kind: channel.SurfaceDM, ID: "u1"},
			Blocks:  []protocol.Block{{Type: protocol.BlockText, Text: "done"}},
		}
		d, err := ch.Send(context.Background(), out)
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		if d.Mode != channel.Delivered {
			t.Fatalf("delivery mode = %q, want delivered", d.Mode)
		}
		sent := h.Sent(t)
		if len(sent) != 1 {
			t.Fatalf("adapter recorded %d messages, want 1", len(sent))
		}
		if sent[0].Text() != "done" {
			t.Fatalf("sent text = %q, want done", sent[0].Text())
		}
	})

	// The core degradation rule: an adapter must never fail a message
	// because it cannot render optional richness. The gateway is allowed to
	// send controls to any channel; capability gating is a UX decision, not
	// a correctness one.
	t.Run("controls degrade instead of failing", func(t *testing.T) {
		ch, h := newChannel(t)
		out := channel.Outbound{
			To:      channel.Identity{Channel: ch.Info().Name, User: "u1"},
			Surface: channel.Surface{Kind: channel.SurfaceDM, ID: "u1"},
			Blocks:  []protocol.Block{{Type: protocol.BlockText, Text: "approve?"}},
			Controls: []channel.Control{
				{Action: "approval:allow", Label: "Allow", Ref: "ap-1", Style: channel.StylePrimary},
				{Action: "approval:deny", Label: "Deny", Ref: "ap-1", Style: channel.StyleDanger},
			},
		}
		if _, err := ch.Send(context.Background(), out); err != nil {
			t.Fatalf("send with controls on channel (interactive=%v): %v", ch.Info().Caps.InteractiveComponents, err)
		}
		sent := h.Sent(t)
		if len(sent) != 1 {
			t.Fatalf("adapter recorded %d messages, want 1", len(sent))
		}
		if !ch.Info().Caps.InteractiveComponents && len(sent[0].Controls) != 0 {
			t.Fatalf("text-only adapter kept %d controls; must strip them", len(sent[0].Controls))
		}
	})

	t.Run("update ref is accepted even without in-place editing", func(t *testing.T) {
		ch, _ := newChannel(t)
		out := channel.Outbound{
			To:        channel.Identity{Channel: ch.Info().Name, User: "u1"},
			Surface:   channel.Surface{Kind: channel.SurfaceDM, ID: "u1"},
			Blocks:    []protocol.Block{{Type: protocol.BlockText, Text: "resolved"}},
			UpdateRef: "msg-1",
		}
		if _, err := ch.Send(context.Background(), out); err != nil {
			t.Fatalf("send with update ref: %v", err)
		}
	})

	t.Run("ack rejects unknown token", func(t *testing.T) {
		ch, _ := newChannel(t)
		err := ch.AckInteraction(context.Background(), channel.InteractionAck{Token: "nope", Action: "approval:allow"})
		if !errors.Is(err, channel.ErrInteractionExpired) {
			t.Fatalf("ack unknown token = %v, want ErrInteractionExpired", err)
		}
	})

	t.Run("ack accepts a live token exactly once", func(t *testing.T) {
		ch, h := newChannel(t)
		if !ch.Info().Caps.InteractiveComponents {
			t.Skip("channel cannot render interactive components")
		}
		h.AllowInteraction(t, "tok-1")
		if err := ch.AckInteraction(context.Background(), channel.InteractionAck{Token: "tok-1", Action: "approval:allow"}); err != nil {
			t.Fatalf("first ack: %v", err)
		}
		if err := ch.AckInteraction(context.Background(), channel.InteractionAck{Token: "tok-1", Action: "approval:allow"}); !errors.Is(err, channel.ErrInteractionExpired) {
			t.Fatalf("second ack = %v, want ErrInteractionExpired", err)
		}
	})

	t.Run("interaction inbound is normalized", func(t *testing.T) {
		ch, h := newChannel(t)
		if !ch.Info().Caps.InteractiveComponents {
			t.Skip("channel cannot render interactive components")
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		got := make(chan channel.Inbound, 1)
		go func() {
			_ = ch.Run(ctx, channel.InboundHandlerFunc(func(_ context.Context, in channel.Inbound) error {
				got <- in
				return nil
			}))
		}()
		if err := h.Deliver(t, channel.Inbound{
			MessageID: "m1",
			Channel:   ch.Info().Name,
			Surface:   channel.Surface{Kind: channel.SurfaceDM, ID: "u1"},
			From:      channel.Identity{Channel: ch.Info().Name, User: "u1"},
			Interaction: &channel.Interaction{
				Token:  "tok-2",
				Action: "approval:allow",
				Ref:    "ap-9",
			},
		}); err != nil {
			t.Fatalf("deliver interaction: %v", err)
		}
		select {
		case in := <-got:
			if in.Interaction == nil {
				t.Fatal("interaction dropped by adapter")
			}
			if in.Interaction.Ref != "ap-9" || in.Interaction.Action != "approval:allow" {
				t.Fatalf("interaction = %+v", *in.Interaction)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("handler never received the interaction inbound")
		}
	})
}

func textInbound(chanName, text string) channel.Inbound {
	return channel.Inbound{
		MessageID:  "m-" + text,
		Channel:    chanName,
		Surface:    channel.Surface{Kind: channel.SurfaceDM, ID: "u1"},
		From:       channel.Identity{Channel: chanName, User: "u1"},
		Blocks:     []protocol.Block{{Type: protocol.BlockText, Text: text}},
		ReceivedAt: time.Now(),
	}
}
