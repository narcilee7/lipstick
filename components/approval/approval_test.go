package approval

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/lipstick-dev/lipstick/components/theme"
	"github.com/lipstick-dev/lipstick/protocol"
)

func req() protocol.ApprovalRequestPayload {
	return protocol.ApprovalRequestPayload{
		ApprovalID: "ap-1",
		Kind:       protocol.ApprovalCommandExecution,
		Title:      "rm -rf dist",
	}
}

func press(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})
	case "left":
		return tea.KeyPressMsg(tea.Key{Code: tea.KeyLeft})
	case "right":
		return tea.KeyPressMsg(tea.Key{Code: tea.KeyRight})
	case "esc":
		return tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc})
	default:
		r := []rune(s)[0]
		return tea.KeyPressMsg(tea.Key{Text: string(r), Code: r})
	}
}

func TestNumberKeysResolve(t *testing.T) {
	cases := map[string]protocol.ApprovalDecision{
		"1": protocol.DecisionAllowOnce,
		"2": protocol.DecisionAllowSession,
		"3": protocol.DecisionDeny,
		"4": protocol.DecisionCancel,
	}
	for key, want := range cases {
		p := New(theme.Plain())
		p.Show(req())
		got, ok := p.Update(press(key))
		if !ok || got != want {
			t.Fatalf("%q = %q, %v; want %q", key, got, ok, want)
		}
	}
}

func TestEnterConfirmsSelection(t *testing.T) {
	p := New(theme.Plain())
	p.Show(req())

	// Default selection is allow once.
	if got, ok := p.Update(press("enter")); !ok || got != protocol.DecisionAllowOnce {
		t.Fatalf("default = %q, %v", got, ok)
	}

	p.Show(req())
	p.Update(press("right"))
	p.Update(press("right"))
	if got, ok := p.Update(press("enter")); !ok || got != protocol.DecisionDeny {
		t.Fatalf("after two rights = %q, %v", got, ok)
	}
}

func TestSelectionWraps(t *testing.T) {
	p := New(theme.Plain())
	p.Show(req())
	p.Update(press("left"))
	if got, ok := p.Update(press("enter")); !ok || got != protocol.DecisionCancel {
		t.Fatalf("wrapped selection = %q, %v", got, ok)
	}
}

func TestInactiveIgnoresKeys(t *testing.T) {
	p := New(theme.Plain())
	if _, ok := p.Update(press("1")); ok {
		t.Fatal("idle panel resolved a decision")
	}
	if p.Active() {
		t.Fatal("panel active without a request")
	}
}

func TestDismissAndRequest(t *testing.T) {
	p := New(theme.Plain())
	p.Show(req())
	if got, ok := p.Request(); !ok || got.ApprovalID != "ap-1" {
		t.Fatalf("Request = %+v, %v", got, ok)
	}
	p.Dismiss()
	if _, ok := p.Request(); ok {
		t.Fatal("dismissed panel still returns a request")
	}
}

func TestViewListsEveryOption(t *testing.T) {
	p := New(theme.Plain())
	p.SetSize(80)
	p.Show(req())

	view := p.View()
	for _, want := range []string{"allow once", "allow session", "deny", "cancel"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "\x1b[") {
		t.Fatalf("plain theme emitted ANSI: %q", view)
	}
}
