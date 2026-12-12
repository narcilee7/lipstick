// Package theme holds the visual vocabulary the TUI components share: styles
// and glyphs, nothing else. Components take a Theme by value, so the same
// transcript can render colored in `lipstick run` and plain in tests.
package theme

import "charm.land/lipgloss/v2"

// Symbols are the glyphs the transcript uses. They live next to the styles so
// an ASCII-only theme can swap them without touching renderers.
type Symbols struct {
	User      string // user message marker
	Assistant string // assistant message marker
	Thought   string // reasoning marker
	Tool      string // tool call marker
	ToolDone  string // tool finished successfully
	ToolFail  string // tool failed
	Error     string
	Notice    string
	Separator string
}

// DefaultSymbols is the "fancy" glyph set.
func DefaultSymbols() Symbols {
	return Symbols{
		User:      "›",
		Assistant: "⏺",
		Thought:   "✻",
		Tool:      "●",
		ToolDone:  "✓",
		ToolFail:  "✕",
		Error:     "✕",
		Notice:    "·",
		Separator: "─",
	}
}

// ASCIISymbols is the fallback glyph set for terminals without Unicode.
func ASCIISymbols() Symbols {
	return Symbols{
		User:      ">",
		Assistant: "*",
		Thought:   "~",
		Tool:      "*",
		ToolDone:  "+",
		ToolFail:  "x",
		Error:     "!",
		Notice:    "-",
		Separator: "-",
	}
}

// Theme is the complete set of styles the components render with.
type Theme struct {
	Dark    bool
	Symbols Symbols

	User      lipgloss.Style
	Assistant lipgloss.Style
	Thought   lipgloss.Style

	ToolName    lipgloss.Style
	ToolArgs    lipgloss.Style
	ToolRunning lipgloss.Style
	ToolDone    lipgloss.Style
	ToolFailed  lipgloss.Style

	Error  lipgloss.Style
	Notice lipgloss.Style
	Muted  lipgloss.Style

	ApprovalFrame    lipgloss.Style
	ApprovalTitle    lipgloss.Style
	ApprovalBody     lipgloss.Style
	ApprovalSelected lipgloss.Style
	ApprovalOption   lipgloss.Style
	ApprovalPrimary  lipgloss.Style
	ApprovalDanger   lipgloss.Style
	ApprovalDone     lipgloss.Style

	StatusBar   lipgloss.Style
	StatusKey   lipgloss.Style
	StatusValue lipgloss.Style
	StatusBusy  lipgloss.Style
	StatusError lipgloss.Style

	ComposerFrame       lipgloss.Style
	ComposerPlaceholder lipgloss.Style

	Help lipgloss.Style

	// plain marks the no-color variant; components use it to keep markdown
	// rendering from reintroducing escape sequences.
	plain bool
}

// New builds the color theme. dark selects the variant of adaptive colors; in
// Bubble Tea that value comes from tea.BackgroundColorMsg.
func New(dark bool) Theme {
	lightDark := lipgloss.LightDark(dark)

	white := lipgloss.Color("#ffffff")
	base := lightDark(lipgloss.Color("#1a1a1a"), lipgloss.Color("#e4e4e4"))
	dim := lightDark(lipgloss.Color("#8a8a8a"), lipgloss.Color("#6c6c6c"))
	faint := lightDark(lipgloss.Color("#b0b0b0"), lipgloss.Color("#4f4f4f"))

	accent := lightDark(lipgloss.Color("#7d56c9"), lipgloss.Color("#bd93f9"))
	blue := lightDark(lipgloss.Color("#3167c9"), lipgloss.Color("#7aa2f7"))
	green := lightDark(lipgloss.Color("#1f7a3d"), lipgloss.Color("#9ece6a"))
	red := lightDark(lipgloss.Color("#b3261e"), lipgloss.Color("#f7768e"))
	yellow := lightDark(lipgloss.Color("#8a5a00"), lipgloss.Color("#e0af68"))
	cyan := lightDark(lipgloss.Color("#0f6f74"), lipgloss.Color("#7dcfff"))

	barBG := lightDark(lipgloss.Color("#ececec"), lipgloss.Color("#2a2a2a"))

	return Theme{
		Dark:    dark,
		Symbols: DefaultSymbols(),

		User:      lipgloss.NewStyle().Foreground(base).Bold(true),
		Assistant: lipgloss.NewStyle().Foreground(base),
		Thought:   lipgloss.NewStyle().Foreground(dim).Italic(true),

		ToolName:    lipgloss.NewStyle().Foreground(yellow).Bold(true),
		ToolArgs:    lipgloss.NewStyle().Foreground(dim),
		ToolRunning: lipgloss.NewStyle().Foreground(blue),
		ToolDone:    lipgloss.NewStyle().Foreground(green),
		ToolFailed:  lipgloss.NewStyle().Foreground(red),

		Error:  lipgloss.NewStyle().Foreground(red),
		Notice: lipgloss.NewStyle().Foreground(faint).Italic(true),
		Muted:  lipgloss.NewStyle().Foreground(dim),

		ApprovalFrame:    lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(accent).Padding(0, 1),
		ApprovalTitle:    lipgloss.NewStyle().Foreground(accent).Bold(true),
		ApprovalBody:     lipgloss.NewStyle().Foreground(base),
		ApprovalSelected: lipgloss.NewStyle().Foreground(white).Background(accent).Bold(true).Padding(0, 1),
		ApprovalOption:   lipgloss.NewStyle().Foreground(dim).Padding(0, 1),
		ApprovalPrimary:  lipgloss.NewStyle().Foreground(green).Bold(true),
		ApprovalDanger:   lipgloss.NewStyle().Foreground(red).Bold(true),
		ApprovalDone:     lipgloss.NewStyle().Foreground(dim).Italic(true),

		StatusBar:   lipgloss.NewStyle().Foreground(base).Background(barBG).Padding(0, 1),
		StatusKey:   lipgloss.NewStyle().Foreground(dim).Background(barBG),
		StatusValue: lipgloss.NewStyle().Foreground(cyan).Background(barBG),
		StatusBusy:  lipgloss.NewStyle().Foreground(yellow).Background(barBG).Bold(true),
		StatusError: lipgloss.NewStyle().Foreground(red).Background(barBG).Bold(true),

		ComposerFrame:       lipgloss.NewStyle().Foreground(faint),
		ComposerPlaceholder: lipgloss.NewStyle().Foreground(dim).Italic(true),

		Help: lipgloss.NewStyle().Foreground(faint),
	}
}

// Plain is the unstyled variant used by tests and by `--no-color`: same
// layout, zero escape sequences.
func Plain() Theme {
	zero := lipgloss.NewStyle()
	return Theme{
		Symbols: ASCIISymbols(),
		plain:   true,

		User:      zero,
		Assistant: zero,
		Thought:   zero,

		ToolName:    zero,
		ToolArgs:    zero,
		ToolRunning: zero,
		ToolDone:    zero,
		ToolFailed:  zero,

		Error:  zero,
		Notice: zero,
		Muted:  zero,

		ApprovalFrame:    lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1),
		ApprovalTitle:    zero,
		ApprovalBody:     zero,
		ApprovalSelected: lipgloss.NewStyle().Padding(0, 1),
		ApprovalOption:   zero,
		ApprovalPrimary:  zero,
		ApprovalDanger:   zero,
		ApprovalDone:     zero,

		StatusBar:   zero,
		StatusKey:   zero,
		StatusValue: zero,
		StatusBusy:  zero,
		StatusError: zero,

		ComposerFrame:       zero,
		ComposerPlaceholder: zero,

		Help: zero,
	}
}

// IsPlain reports whether the theme is the no-color variant.
func (t Theme) IsPlain() bool { return t.plain }

// WithSymbols returns a copy of the theme with a different glyph set.
func (t Theme) WithSymbols(s Symbols) Theme {
	t.Symbols = s
	return t
}
