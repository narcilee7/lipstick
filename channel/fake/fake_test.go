package fake_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/channel/conformance"
	"github.com/lipstick-dev/lipstick/channel/fake"
	"github.com/lipstick-dev/lipstick/protocol"
)

// harness adapts the fake channel to the conformance Harness contract.
type harness struct{ ch *fake.Channel }

func (h harness) Deliver(t *testing.T, in channel.Inbound) error {
	t.Helper()
	return h.ch.Deliver(in)
}

func (h harness) Sent(*testing.T) []channel.Outbound { return h.ch.Sent() }

func (h harness) AllowInteraction(_ *testing.T, token string) { h.ch.AllowInteraction(token) }

func newFake(caps channel.Capabilities) conformance.Factory {
	return func(t *testing.T) (channel.Channel, conformance.Harness) {
		ch := fake.New(fake.Options{Caps: caps})
		t.Cleanup(func() {
			// Run is started by the suite; nothing to close here because
			// the suite cancels its own context.
		})
		return ch, harness{ch: ch}
	}
}

func TestChannelConformanceInteractive(t *testing.T) {
	conformance.RunChannelSuite(t, newFake(fake.AllCaps()))
}

// A text-only channel must pass the same suite: capability gaps degrade,
// they do not skip assertions.
func TestChannelConformanceTextOnly(t *testing.T) {
	conformance.RunChannelSuite(t, newFake(channel.Capabilities{}))
}

// A channel that the platform holds for us (store-and-forward, no proactive
// push) is the WhatsApp shape.
func TestChannelConformanceStoreAndForward(t *testing.T) {
	conformance.RunChannelSuite(t, newFake(channel.Capabilities{StoreAndForward: true}))
}

func TestDeliverAfterRunStops(t *testing.T) {
	ch := fake.New(fake.Options{Caps: fake.AllCaps()})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ch.Run(ctx, channel.InboundHandlerFunc(func(context.Context, channel.Inbound) error { return nil }))
	}()
	if !ch.WaitReady(2 * time.Second) {
		t.Fatal("Run did not start")
	}
	cancel()
	<-done
	if err := ch.Deliver(channel.Inbound{Blocks: []protocol.Block{{Type: protocol.BlockText, Text: "late"}}}); !errors.Is(err, channel.ErrClosed) {
		t.Fatalf("deliver after stop = %v, want ErrClosed", err)
	}
}
