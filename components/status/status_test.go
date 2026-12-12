package status

import (
	"strings"
	"testing"

	"charm.land/bubbles/v2/spinner"

	"github.com/lipstick-dev/lipstick/components/theme"
	"github.com/lipstick-dev/lipstick/protocol"
)

func TestCompact(t *testing.T) {
	cases := map[int]string{
		0:       "0",
		999:     "999",
		1000:    "1k",
		1234:    "1.2k",
		999999:  "1000k",
		2000000: "2M",
		1500000: "1.5M",
	}
	for n, want := range cases {
		if got := compact(n); got != want {
			t.Fatalf("compact(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestViewShowsSessionFacts(t *testing.T) {
	m := New(theme.Plain())
	m.SetSize(100)
	m.Harness = "pi"
	m.Model = "claude-sonnet-4"
	m.Session = "s-1"
	m.Usage = protocol.UsagePayload{InputTokens: 1200, OutputTokens: 3400, CostUSD: 0.05}

	view := m.View()
	for _, want := range []string{"idle", "pi", "claude-sonnet-4", "1.2k in", "3.4k out", "$0.05", "s-1"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "\x1b[") {
		t.Fatalf("plain theme emitted ANSI: %q", view)
	}
}

func TestBusyStates(t *testing.T) {
	for _, s := range []State{Thinking, Streaming, Tool} {
		if !s.Busy() {
			t.Fatalf("%q should be busy", s)
		}
	}
	for _, s := range []State{Idle, WaitingApproval, Errored} {
		if s.Busy() {
			t.Fatalf("%q should not be busy", s)
		}
	}
}

func TestAddUsageAccumulates(t *testing.T) {
	m := New(theme.Plain())
	m.AddUsage(protocol.UsagePayload{InputTokens: 10, OutputTokens: 2, CostUSD: 0.01})
	m.AddUsage(protocol.UsagePayload{InputTokens: 5, OutputTokens: 3, CostUSD: 0.02})

	if m.Usage.InputTokens != 15 || m.Usage.OutputTokens != 5 {
		t.Fatalf("usage = %+v", m.Usage)
	}
	if m.Usage.CostUSD < 0.029 || m.Usage.CostUSD > 0.031 {
		t.Fatalf("cost = %v", m.Usage.CostUSD)
	}
}

func TestViewIsSingleLine(t *testing.T) {
	m := New(theme.Plain())
	m.SetSize(40)
	m.Model = strings.Repeat("very-long-model-name", 5)
	if got := strings.Count(m.View(), "\n"); got != 0 {
		t.Fatalf("status bar rendered %d newlines", got)
	}
}

func TestSpinnerAndErrors(t *testing.T) {
	m := New(theme.Plain())
	if m.StartSpinner() == nil {
		t.Fatal("StartSpinner returned nil")
	}
	m.State = Streaming
	if !m.Busy() {
		t.Fatal("streaming should be busy")
	}
	m.Update(spinner.TickMsg{})

	m.State = Errored
	m.Err = "first line\nsecond line"
	view := m.View()
	if !strings.Contains(view, "error") || !strings.Contains(view, "first line") {
		t.Fatalf("error not shown:\n%s", view)
	}
	if strings.Contains(view, "second line") {
		t.Fatalf("error spilled to a second row:\n%s", view)
	}
}
