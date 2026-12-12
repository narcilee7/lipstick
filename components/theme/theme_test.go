package theme

import (
	"strings"
	"testing"
)

func TestPlainIsMarkedAndColorless(t *testing.T) {
	th := Plain()
	if !th.IsPlain() {
		t.Fatal("Plain() not marked plain")
	}
	out := th.User.Render("hello") + th.Error.Render("boom") + th.ApprovalTitle.Render("t")
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("plain theme rendered ANSI: %q", out)
	}
}

func TestColorThemeIsNotPlain(t *testing.T) {
	if New(true).IsPlain() {
		t.Fatal("color theme marked plain")
	}
	if New(true).Symbols.User == "" {
		t.Fatal("color theme has no symbols")
	}
}

func TestWithSymbolsDoesNotMutateOriginal(t *testing.T) {
	th := Plain()
	custom := th.WithSymbols(ASCIISymbols())
	custom.Symbols.User = "$"

	if th.Symbols.User != ">" {
		t.Fatalf("original symbols mutated: %q", th.Symbols.User)
	}
	if custom.Symbols.User != "$" {
		t.Fatalf("custom symbols = %q", custom.Symbols.User)
	}
}
