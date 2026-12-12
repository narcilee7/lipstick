// Package terminal implements the channel contract over stdin/stdout. It is
// the local-first adapter: no transport, no tokens, no dependency, and the
// degradation path every other adapter copies.
//
// Terminal has no interactive components, so approvals arrive as text with
// action hints and are answered by typing ("allow ap-1"). That is exactly the
// path a button-less IM channel takes, which makes this adapter the cheapest
// way to exercise the whole approval round trip.
package terminal

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/protocol"
)

// Channel is a stdin/stdout channel adapter.
type Channel struct {
	local string // principal-less local user id
	in    io.Reader
	out   io.Writer

	mu sync.Mutex // serializes writes

	ready chan struct{}
	once  sync.Once
}

var _ channel.Channel = (*Channel)(nil)

// New builds a terminal adapter. user is the identity local input is
// attributed to (usually "local").
func New(in io.Reader, out io.Writer, user string) *Channel {
	if user == "" {
		user = "local"
	}
	return &Channel{local: user, in: in, out: out, ready: make(chan struct{})}
}

// Info implements channel.Channel. A terminal can print at any moment
// (proactive push), cannot render buttons, and holds nothing for us.
func (c *Channel) Info() channel.ChannelInfo {
	return channel.ChannelInfo{
		Name:      channel.NameTerminal,
		Version:   "1",
		Transport: channel.TransportStdin,
		Caps: channel.Capabilities{
			ProactivePush:         true,
			InteractiveComponents: false,
			StoreAndForward:       false,
		},
	}
}

// Run implements channel.Channel: one inbound message per line.
func (c *Channel) Run(ctx context.Context, h channel.InboundHandler) error {
	c.once.Do(func() { close(c.ready) })
	r := bufio.NewReader(c.in)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		line, err := r.ReadString('\n')
		if line != "" {
			in := channel.Inbound{
				MessageID:  fmt.Sprintf("t-%d", time.Now().UnixNano()),
				Channel:    channel.NameTerminal,
				Surface:    channel.Surface{Kind: channel.SurfaceTerminal, ID: c.local},
				From:       channel.Identity{Channel: channel.NameTerminal, User: c.local},
				Blocks:     []protocol.Block{{Type: protocol.BlockText, Text: trimNewline(line)}},
				ReceivedAt: time.Now(),
			}
			if herr := h.HandleInbound(ctx, in); herr != nil {
				return herr
			}
		}
		if err != nil {
			if err == io.EOF {
				return ctx.Err()
			}
			return err
		}
	}
}

// Send implements channel.Channel. Blocks are rendered to text; controls
// degrade to numbered action hints carrying their canonical action id.
func (c *Channel) Send(_ context.Context, out channel.Outbound) (channel.Delivery, error) {
	var b []byte
	for _, blk := range out.Blocks {
		b = append(b, renderBlock(blk)...)
		b = append(b, '\n')
	}
	for i, ctrl := range out.Controls {
		b = append(b, fmt.Sprintf("  [%d] %s  (%s %s)\n", i+1, ctrl.Label, ctrl.Action, ctrl.Ref)...)
	}
	return c.write(string(b))
}

func (c *Channel) write(s string) (channel.Delivery, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := io.WriteString(c.out, s); err != nil {
		return channel.Delivery{}, err
	}
	return channel.Delivery{MessageID: "", Mode: channel.Delivered}, nil
}

// AckInteraction implements channel.Channel. There are no callback tokens on
// a terminal; answers arrive as typed text and are resolved by the gateway.
func (c *Channel) AckInteraction(context.Context, channel.InteractionAck) error {
	return channel.ErrInteractionExpired
}

// WaitReady blocks until Run has started serving stdin.
func (c *Channel) WaitReady(timeout time.Duration) bool {
	select {
	case <-c.ready:
		return true
	case <-time.After(timeout):
		return false
	}
}

func renderBlock(b protocol.Block) string {
	switch b.Type {
	case protocol.BlockText:
		return b.Text
	case protocol.BlockImage:
		if b.Path != "" {
			return "[image] " + b.Path
		}
		return fmt.Sprintf("[image] %s (%d bytes)", b.MIMEType, len(b.Data))
	case protocol.BlockFileRef:
		return "[file] " + b.Path
	default:
		return "[unknown block]"
	}
}

func trimNewline(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}

// ParseChoice maps a typed number ("2") to the control it selects. The
// gateway uses this when a text-only channel displays numbered controls.
func ParseChoice(s string, controls []channel.Control) (channel.Control, bool) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > len(controls) {
		return channel.Control{}, false
	}
	return controls[n-1], true
}
