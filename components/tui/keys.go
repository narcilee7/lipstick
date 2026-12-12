package tui

import "charm.land/bubbles/v2/key"

// KeyMap is the app-level key map. Component-internal keys (cursor movement,
// selection) stay inside the components; this map is only what the shell binds
// globally, so it can be shown in help and rebound in one place.
type KeyMap struct {
	Send      key.Binding
	Newline   key.Binding
	Quit      key.Binding
	Interrupt key.Binding

	ScrollUp   key.Binding
	ScrollDown key.Binding
	PageUp     key.Binding
	PageDown   key.Binding
	ScrollTail key.Binding
	Help       key.Binding

	ApproveKey key.Binding
	SessionKey key.Binding
	DenyKey    key.Binding
	CancelKey  key.Binding
}

// DefaultKeyMap matches the muscle memory of other agent CLIs: Enter sends,
// Alt+Enter inserts a newline, Ctrl+C interrupts a running turn (and quits when
// idle), PgUp/PgDn and Alt+arrows scroll the transcript.
func DefaultKeyMap() KeyMap {
	return KeyMap{
		Send:      key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "send")),
		Newline:   key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"), key.WithHelp("alt+enter", "newline")),
		Quit:      key.NewBinding(key.WithKeys("ctrl+c", "ctrl+q"), key.WithHelp("ctrl+c", "quit")),
		Interrupt: key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "interrupt")),

		ScrollUp:   key.NewBinding(key.WithKeys("alt+up"), key.WithHelp("alt+up", "scroll up")),
		ScrollDown: key.NewBinding(key.WithKeys("alt+down"), key.WithHelp("alt+down", "scroll down")),
		PageUp:     key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup", "page up")),
		PageDown:   key.NewBinding(key.WithKeys("pgdown"), key.WithHelp("pgdown", "page down")),
		ScrollTail: key.NewBinding(key.WithKeys("alt+end"), key.WithHelp("alt+end", "tail")),
		Help:       key.NewBinding(key.WithKeys("ctrl+g"), key.WithHelp("ctrl+g", "help")),

		ApproveKey: key.NewBinding(key.WithKeys("1", "a"), key.WithHelp("1/a", "allow once")),
		SessionKey: key.NewBinding(key.WithKeys("2", "s"), key.WithHelp("2/s", "allow session")),
		DenyKey:    key.NewBinding(key.WithKeys("3", "d"), key.WithHelp("3/d", "deny")),
		CancelKey:  key.NewBinding(key.WithKeys("4", "esc"), key.WithHelp("4/esc", "cancel")),
	}
}

// ShortHelp implements help.KeyMap.
func (k KeyMap) ShortHelp() []key.Binding {
	return []key.Binding{k.Send, k.Newline, k.ScrollUp, k.Interrupt, k.Quit}
}

// FullHelp implements help.KeyMap.
func (k KeyMap) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Send, k.Newline, k.Interrupt, k.Quit, k.Help},
		{k.ScrollUp, k.ScrollDown, k.PageUp, k.PageDown, k.ScrollTail},
	}
}
