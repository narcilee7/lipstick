package terminal_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/channel/terminal"
	"github.com/lipstick-dev/lipstick/protocol"
)

// syncBuf is a concurrency-safe buffer: Run and Send are called from
// different goroutines in production.
type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestInboundLinesBecomeMessages(t *testing.T) {
	in, inWriter := io.Pipe()
	out := &syncBuf{}
	ch := terminal.New(in, out, "local")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	got := make(chan channel.Inbound, 4)
	go func() {
		_ = ch.Run(ctx, channel.InboundHandlerFunc(func(_ context.Context, msg channel.Inbound) error {
			got <- msg
			return nil
		}))
	}()
	if !ch.WaitReady(2 * time.Second) {
		t.Fatal("Run did not start")
	}

	if _, err := inWriter.Write([]byte("hello\r\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-got:
		if msg.Text() != "hello" {
			t.Fatalf("text = %q, want hello", msg.Text())
		}
		if msg.From.User != "local" || msg.Channel != channel.NameTerminal {
			t.Fatalf("identity = %+v", msg.From)
		}
		if msg.Surface.Kind != channel.SurfaceTerminal {
			t.Fatalf("surface = %+v", msg.Surface)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no inbound message")
	}
}

func TestControlsDegradeToNumberedHints(t *testing.T) {
	out := &syncBuf{}
	ch := terminal.New(strings.NewReader(""), out, "local")

	if _, err := ch.Send(context.Background(), channel.Outbound{
		Blocks: []protocol.Block{{Type: protocol.BlockText, Text: "allow rm -rf?"}},
		Controls: []channel.Control{
			{Action: "approval:allow", Label: "Allow", Ref: "ap-1", Style: channel.StylePrimary},
			{Action: "approval:deny", Label: "Deny", Ref: "ap-1", Style: channel.StyleDanger},
		},
	}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "allow rm -rf?") {
		t.Fatalf("output missing text: %q", got)
	}
	if !strings.Contains(got, "[1] Allow") || !strings.Contains(got, "approval:allow ap-1") {
		t.Fatalf("output missing action hint: %q", got)
	}
}

func TestNonTextBlocksRender(t *testing.T) {
	out := &syncBuf{}
	ch := terminal.New(strings.NewReader(""), out, "local")
	if _, err := ch.Send(context.Background(), channel.Outbound{Blocks: []protocol.Block{
		{Type: protocol.BlockImage, MIMEType: "image/png", Data: []byte{1, 2, 3}},
		{Type: protocol.BlockFileRef, Path: "/tmp/a.log"},
	}}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "[image] image/png (3 bytes)") || !strings.Contains(got, "[file] /tmp/a.log") {
		t.Fatalf("output = %q", got)
	}
}

func TestNoInteractionTokens(t *testing.T) {
	ch := terminal.New(strings.NewReader(""), io.Discard, "local")
	if err := ch.AckInteraction(context.Background(), channel.InteractionAck{Token: "x"}); !errors.Is(err, channel.ErrInteractionExpired) {
		t.Fatalf("ack = %v, want ErrInteractionExpired", err)
	}
}

func TestParseChoice(t *testing.T) {
	controls := []channel.Control{
		{Action: "approval:allow", Ref: "ap-1"},
		{Action: "approval:deny", Ref: "ap-1"},
	}
	if c, ok := terminal.ParseChoice("2", controls); !ok || c.Action != "approval:deny" {
		t.Fatalf("choice 2 = %+v, %v", c, ok)
	}
	for _, bad := range []string{"0", "3", "", "allow"} {
		if _, ok := terminal.ParseChoice(bad, controls); ok {
			t.Fatalf("choice %q should be invalid", bad)
		}
	}
}
