package composer

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/lipstick-dev/lipstick/components/theme"
)

func runeKey(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg(tea.Key{Text: string(r), Code: r})
}

func special(code rune, mod tea.KeyMod) tea.KeyPressMsg {
	return tea.KeyPressMsg(tea.Key{Code: code, Mod: mod})
}

func TestTakePreservesContentAndClears(t *testing.T) {
	c := New(theme.Plain(), "")
	c.SetValue("  hello  ")

	// Indentation and inner spacing belong to the user (pasted code), only
	// trailing newlines are trimmed.
	got, ok := c.Take()
	if !ok || got != "  hello  " {
		t.Fatalf("Take = %q, %v", got, ok)
	}
	if c.Value() != "" {
		t.Fatalf("buffer not cleared: %q", c.Value())
	}
	if _, ok := c.Take(); ok {
		t.Fatal("empty buffer must not submit")
	}
}

func TestTakeKeepsIndentation(t *testing.T) {
	c := New(theme.Plain(), "")
	c.SetValue("    func main() {}\n")

	got, ok := c.Take()
	if !ok || got != "    func main() {}" {
		t.Fatalf("Take = %q, %v", got, ok)
	}

	c.SetValue("   \n\t\n")
	if _, ok := c.Take(); ok {
		t.Fatal("whitespace-only buffer must not submit")
	}
}

func TestRestoreFailedSubmission(t *testing.T) {
	c := New(theme.Plain(), "")
	c.SetValue("  retry me")
	text, _ := c.Take()
	if len(c.History()) != 1 {
		t.Fatalf("history = %v", c.History())
	}

	c.Restore(text)
	if c.Value() != "  retry me" {
		t.Fatalf("value = %q", c.Value())
	}
	if len(c.History()) != 0 {
		t.Fatalf("failed submission left in history: %v", c.History())
	}

	// If the user already started typing, the draft must win.
	c.SetValue("new text")
	c.Restore("stale")
	if c.Value() != "new text" {
		t.Fatalf("restore clobbered typing: %q", c.Value())
	}
}

func TestEnterIsNotNewline(t *testing.T) {
	c := New(theme.Plain(), "")
	c.SetValue("line")

	// Enter is the app's send key; the editor must not insert a newline.
	c.Update(special(tea.KeyEnter, 0))
	if strings.Contains(c.Value(), "\n") {
		t.Fatalf("enter inserted a newline: %q", c.Value())
	}

	// Alt+Enter is the newline binding.
	c.Update(special(tea.KeyEnter, tea.ModAlt))
	if !strings.Contains(c.Value(), "\n") {
		t.Fatalf("alt+enter did not insert a newline: %q", c.Value())
	}
}

func TestHistoryWalksBackAndForth(t *testing.T) {
	c := New(theme.Plain(), "")
	for _, s := range []string{"one", "two"} {
		c.SetValue(s)
		if _, ok := c.Take(); !ok {
			t.Fatalf("Take(%q) failed", s)
		}
	}

	c.Update(special(tea.KeyUp, 0))
	if c.Value() != "two" {
		t.Fatalf("first up = %q, want two", c.Value())
	}
	c.Update(special(tea.KeyUp, 0))
	if c.Value() != "one" {
		t.Fatalf("second up = %q, want one", c.Value())
	}
	c.Update(special(tea.KeyDown, 0))
	if c.Value() != "two" {
		t.Fatalf("down = %q, want two", c.Value())
	}
	c.Update(special(tea.KeyDown, 0))
	if c.Value() != "" {
		t.Fatalf("second down = %q, want the empty draft", c.Value())
	}
}

func TestHistoryIsIgnoredMidBuffer(t *testing.T) {
	c := New(theme.Plain(), "")
	c.SetValue("first")
	c.Take()
	c.SetValue("line1")

	c.Update(special(tea.KeyUp, 0))
	if c.Value() != "line1" {
		t.Fatalf("history hijacked a single-line edit: %q", c.Value())
	}

	// With two lines, up inside the buffer moves the cursor, not history.
	c.SetValue("line1\nline2")
	c.Update(special(tea.KeyUp, 0))
	if c.Value() != "line1\nline2" {
		t.Fatalf("history hijacked a multiline buffer: %q", c.Value())
	}
}

func TestTypingInsertsText(t *testing.T) {
	c := New(theme.Plain(), "")
	for _, r := range "hi" {
		c.Update(runeKey(r))
	}
	if c.Value() != "hi" {
		t.Fatalf("value = %q", c.Value())
	}
}

func TestSizeFocusAndView(t *testing.T) {
	c := New(theme.Plain(), "Say something")
	c.SetSize(40)
	if c.Height() < 1 {
		t.Fatalf("height = %d", c.Height())
	}
	if !c.Focused() {
		t.Fatal("composer should start focused")
	}
	c.Blur()
	if c.Focused() {
		t.Fatal("blur did not release focus")
	}
	c.Focus()
	if !c.Focused() {
		t.Fatal("focus did not take")
	}
	if !strings.Contains(c.View(), "Say something") {
		t.Fatalf("placeholder missing:\n%s", c.View())
	}
	if strings.Contains(c.View(), "\x1b[") {
		t.Fatalf("plain composer emitted ANSI: %q", c.View())
	}
}

func TestHistoryCopy(t *testing.T) {
	c := New(theme.Plain(), "")
	c.SetValue("kept")
	c.Take()

	got := c.History()
	if len(got) != 1 || got[0] != "kept" {
		t.Fatalf("history = %v", got)
	}
	got[0] = "mutated"
	if c.History()[0] != "kept" {
		t.Fatal("History leaked its backing array")
	}
}
