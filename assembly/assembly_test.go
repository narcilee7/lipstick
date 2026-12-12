package assembly

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/protocol"
)

type stubProvider struct {
	name  string
	frags []Fragment
	err   error
	seen  Turn
	calls int
}

func (p *stubProvider) Name() string { return p.name }
func (p *stubProvider) Contribute(_ context.Context, turn Turn) ([]Fragment, error) {
	p.calls++
	p.seen = turn
	return p.frags, p.err
}

// Ordering must be a pure function of the fragments, not of registration
// order: reproducible context is what makes "why did it answer that"
// answerable.
func TestOrderingIsDeterministic(t *testing.T) {
	a := New(
		&stubProvider{name: "memory", frags: []Fragment{{Source: "memory", Priority: 80, Text: "m"}}},
		&stubProvider{name: "skill/review", frags: []Fragment{{Source: "skill/review", Priority: 60, Text: "s"}}},
		&stubProvider{name: "policy", frags: []Fragment{{Source: "policy", Priority: 100, Text: "p"}}},
	)
	res, err := a.Assemble(context.Background(), Turn{Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(res.Sources(), ",")
	if got != "policy,memory,skill/review" {
		t.Fatalf("sources = %q", got)
	}
	if !strings.Contains(res.Text, "## policy\np") {
		t.Fatalf("text = %q", res.Text)
	}
}

func TestSamePriorityOrderedBySource(t *testing.T) {
	a := New(&stubProvider{name: "x", frags: []Fragment{
		{Source: "b", Priority: 10, Text: "b"},
		{Source: "a", Priority: 10, Text: "a"},
	}})
	res, _ := a.Assemble(context.Background(), Turn{})
	if got := strings.Join(res.Sources(), ","); got != "a,b" {
		t.Fatalf("sources = %q", got)
	}
}

// A provider failure degrades the context, never the turn: memory being down
// must not stop the agent from answering.
func TestProviderErrorIsIsolated(t *testing.T) {
	broken := &stubProvider{name: "memory", err: errors.New("index offline")}
	ok := &stubProvider{name: "policy", frags: []Fragment{{Source: "policy", Priority: 100, Text: "p"}}}
	a := New(broken, ok)

	res, err := a.Assemble(context.Background(), Turn{})
	if err != nil {
		t.Fatalf("assemble error = %v", err)
	}
	if len(res.Errors) != 1 || res.Errors[0].Provider != "memory" {
		t.Fatalf("errors = %v", res.Errors)
	}
	if res.Empty() {
		t.Fatal("a broken provider erased the intact one")
	}
}

func TestBudgetDropsLowPriorityFirst(t *testing.T) {
	a := New(&stubProvider{name: "x", frags: []Fragment{
		{Source: "memory", Priority: 80, Text: strings.Repeat("m", 60)},
		{Source: "history", Priority: 20, Text: strings.Repeat("h", 60)},
	}}).WithBudget(90)

	res, err := a.Assemble(context.Background(), Turn{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fragments) != 1 || res.Fragments[0].Source != "memory" {
		t.Fatalf("fragments = %v", res.Sources())
	}
	if len(res.Dropped) != 1 || res.Dropped[0].Source != "history" {
		t.Fatalf("dropped = %v", res.Dropped)
	}
	if res.Bytes > 90 {
		t.Fatalf("bytes = %d, over budget", res.Bytes)
	}
}

func TestTruncationIsUTF8Safe(t *testing.T) {
	text := strings.Repeat("记忆", 100) // 3 bytes per rune
	a := New(&stubProvider{name: "x", frags: []Fragment{{Source: "memory", Text: text}}}).WithBudget(64)
	res, err := a.Assemble(context.Background(), Turn{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated {
		t.Fatal("expected truncation")
	}
	if !strings.HasPrefix(res.Text, "## memory\n") {
		t.Fatalf("text = %q", res.Text)
	}
	body := strings.TrimPrefix(res.Text, "## memory\n")
	if !utf8Valid(body) {
		t.Fatalf("truncation split a rune: %q", body)
	}
	if res.Bytes > 64 {
		t.Fatalf("bytes = %d", res.Bytes)
	}
}

func TestMaxFragmentCapsOneProvider(t *testing.T) {
	a := New(&stubProvider{name: "x", frags: []Fragment{
		{Source: "memory", Text: strings.Repeat("a", 100)},
	}}).WithMaxFragment(20)

	res, _ := a.Assemble(context.Background(), Turn{})
	if !res.Truncated {
		t.Fatal("expected truncation")
	}
	if len(res.Fragments) != 1 || len(res.Fragments[0].Text) != 20 {
		t.Fatalf("fragment = %+v", res.Fragments)
	}
}

func TestCanceledContextErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(&stubProvider{name: "x"}).Assemble(ctx, Turn{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestTurnNowDefaultsFromClock(t *testing.T) {
	fixed := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	p := &stubProvider{name: "x"}
	if _, err := New(p).WithClock(func() time.Time { return fixed }).Assemble(context.Background(), Turn{}); err != nil {
		t.Fatal(err)
	}
	if !p.seen.Now.Equal(fixed) {
		t.Fatalf("now = %v", p.seen.Now)
	}
}

func TestNilAssemblerIsEmpty(t *testing.T) {
	var a *Assembler
	res, err := a.Assemble(context.Background(), Turn{})
	if err != nil || !res.Empty() {
		t.Fatalf("res=%v err=%v", res, err)
	}
}

func TestWithoutEphemeral(t *testing.T) {
	evs := []protocol.Event{{Type: protocol.EventTextDelta}, {Type: protocol.EventToolCall}, {Type: protocol.EventProgress}}
	got := WithoutEphemeral(evs)
	if len(got) != 1 || got[0].Type != protocol.EventToolCall {
		t.Fatalf("got = %v", got)
	}
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == '\uFFFD' {
			return false
		}
	}
	return true
}

// The result carries the budget it ran under and hands the engine-reported
// prompt size to providers; both are what make context accounting auditable
// without pretending lipstick tokenizes.
func TestBudgetAndInputTokensAreObservable(t *testing.T) {
	p := &stubProvider{name: "x"}
	a := New(p).WithBudget(123)
	res, err := a.Assemble(context.Background(), Turn{TurnID: "t1", InputTokens: 999})
	if err != nil {
		t.Fatal(err)
	}
	if res.Budget != 123 {
		t.Fatalf("budget = %d", res.Budget)
	}
	if p.seen.InputTokens != 999 || p.seen.TurnID != "t1" {
		t.Fatalf("turn seen = %+v", p.seen)
	}
}
