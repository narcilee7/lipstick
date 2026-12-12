package gateway_test

import (
	"context"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/channel/fake"
	"github.com/lipstick-dev/lipstick/gateway"
)

type memCtl struct {
	text      string
	forgotten []string
}

func (m *memCtl) Read(context.Context) (string, error) { return m.text, nil }
func (m *memCtl) Correct(_ context.Context, text string) error {
	m.text = text
	return nil
}
func (m *memCtl) Forget(_ context.Context, query string) (int, error) {
	m.forgotten = append(m.forgotten, query)
	if !strings.Contains(m.text, query) {
		return 0, nil
	}
	m.text = ""
	return 1, nil
}

func TestOwnerCanReadCorrectAndForgetMemory(t *testing.T) {
	mem := &memCtl{text: "the password is swordfish"}
	f := newFixture(t, fake.AllCaps(), func(cfg *gateway.Config) { cfg.Memory = mem })
	ctx := context.Background()

	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "memory")); err != nil {
		t.Fatal(err)
	}
	if len(f.sink.turns()) != 0 {
		t.Fatal("a memory command reached the agent")
	}
	if sent := f.ch.Sent(); len(sent) != 1 || !strings.Contains(sent[0].Text(), "swordfish") {
		t.Fatalf("sent = %+v", sent)
	}

	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "forget swordfish")); err != nil {
		t.Fatal(err)
	}
	if len(mem.forgotten) != 1 || mem.forgotten[0] != "swordfish" {
		t.Fatalf("forgotten = %+v", mem.forgotten)
	}

	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "memory set likes tea")); err != nil {
		t.Fatal(err)
	}
	if mem.text != "likes tea" {
		t.Fatalf("text = %q", mem.text)
	}
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "/memory")); err != nil {
		t.Fatal(err)
	}
	last := f.ch.Sent()
	if !strings.Contains(last[len(last)-1].Text(), "likes tea") {
		t.Fatalf("sent = %+v", last)
	}
}

func TestOrdinaryTextIsNotAMemoryCommand(t *testing.T) {
	f := newFixture(t, fake.AllCaps(), func(cfg *gateway.Config) { cfg.Memory = &memCtl{} })
	if err := f.svc.HandleInbound(context.Background(), textInbound("fake", "u1", "memory palace")); err != nil {
		t.Fatal(err)
	}
	if len(f.sink.turns()) != 1 {
		t.Fatal("ordinary text was eaten as a memory command")
	}
}
