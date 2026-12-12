// Package composer is the input line: a multiline editor with prompt history.
// It composes bubbles' textarea rather than reimplementing cursor movement,
// selection and paste; what it adds is the agent-CLI convention (Enter sends,
// Alt+Enter breaks the line) and up/down history that only kicks in at the
// edges of the buffer.
package composer

import (
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lipstick-dev/lipstick/components/theme"
)

// Model is the composer state.
type Model struct {
	theme   theme.Theme
	ta      textarea.Model
	history []string
	// histCursor is the index into history while browsing; len(history) means
	// "editing a fresh draft".
	histCursor int
	draft      string
	width      int
}

// New builds a focused composer.
func New(th theme.Theme, placeholder string) *Model {
	m := &Model{theme: th, width: 80}
	m.ta = textarea.New()
	m.ta.Prompt = th.Symbols.User + " "
	if placeholder == "" {
		placeholder = "Send a message"
	}
	m.ta.Placeholder = placeholder
	m.ta.ShowLineNumbers = false
	m.ta.CharLimit = 0
	m.ta.DynamicHeight = true
	m.ta.MinHeight = 1
	m.ta.MaxHeight = 10
	m.ta.KeyMap.InsertNewline = keyAltEnter()
	// The virtual cursor paints a reverse-video block; the plain theme exists
	// to produce byte-for-byte clean output, so hand the cursor to the
	// terminal instead.
	if th.IsPlain() {
		m.ta.SetVirtualCursor(false)
	}
	m.applyStyles()
	m.ta.Focus()
	m.histCursor = 0
	return m
}

func keyAltEnter() key.Binding {
	return key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"), key.WithHelp("alt+enter", "newline"))
}

func (m *Model) applyStyles() {
	styles := textarea.DefaultStyles(m.theme.Dark)
	base := lipgloss.NewStyle()
	state := textarea.StyleState{
		Base:             base,
		Text:             m.theme.User,
		LineNumber:       m.theme.Muted,
		CursorLineNumber: m.theme.Muted,
		CursorLine:       base,
		EndOfBuffer:      m.theme.Muted,
		Placeholder:      m.theme.ComposerPlaceholder,
		Prompt:           m.theme.Muted,
		Selection:        lipgloss.NewStyle().Reverse(true),
	}
	styles.Focused = state
	styles.Blurred = state
	m.ta.SetStyles(styles)
}

// SetTheme re-styles the editor. The buffer and history survive a theme swap
// (terminal background changes mid-session).
func (m *Model) SetTheme(th theme.Theme) {
	m.theme = th
	m.applyStyles()
	if th.IsPlain() {
		m.ta.SetVirtualCursor(false)
	} else {
		m.ta.SetVirtualCursor(true)
	}
}

// SetSize sets the render width.
func (m *Model) SetSize(width int) {
	m.width = width
	m.ta.SetWidth(max(width, 10))
}

// Focus gives the editor the cursor.
func (m *Model) Focus() tea.Cmd { return m.ta.Focus() }

// Blur releases the cursor.
func (m *Model) Blur() { m.ta.Blur() }

// Focused reports whether the editor owns the cursor.
func (m *Model) Focused() bool { return m.ta.Focused() }

// Value returns the current buffer.
func (m *Model) Value() string { return m.ta.Value() }

// SetValue replaces the buffer and puts the cursor at the end.
func (m *Model) SetValue(s string) {
	m.ta.SetValue(s)
	m.ta.MoveToEnd()
}

// Height is the number of rows the editor currently occupies.
func (m *Model) Height() int { return m.ta.Height() }

// Reset clears the buffer and leaves history browsing.
func (m *Model) Reset() {
	m.ta.Reset()
	m.histCursor = len(m.history)
	m.draft = ""
}

// Update forwards a message to the editor, intercepting up/down at the edges
// of the buffer for history navigation.
func (m *Model) Update(msg tea.Msg) tea.Cmd {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "up", "ctrl+p":
			// Only enter history from an untouched buffer (or while already
			// browsing it); otherwise up moves the cursor.
			if m.ta.Line() == 0 && len(m.history) > 0 && (m.browsing() || m.ta.Value() == "") {
				m.prevHistory()
				return nil
			}
		case "down", "ctrl+n":
			if m.ta.Line() >= max(m.ta.LineCount()-1, 0) && m.histCursor < len(m.history) {
				m.nextHistory()
				return nil
			}
		}
	}
	var cmd tea.Cmd
	m.ta, cmd = m.ta.Update(msg)
	return cmd
}

func (m *Model) browsing() bool { return m.histCursor < len(m.history) }

func (m *Model) prevHistory() {
	if m.histCursor == len(m.history) {
		m.draft = m.ta.Value()
	}
	if m.histCursor > 0 {
		m.histCursor--
	}
	m.SetValue(m.history[m.histCursor])
}

func (m *Model) nextHistory() {
	m.histCursor++
	if m.histCursor >= len(m.history) {
		m.histCursor = len(m.history)
		m.SetValue(m.draft)
		return
	}
	m.SetValue(m.history[m.histCursor])
}

// Take returns the buffer as a submission and clears it. It reports false for
// an empty (or whitespace-only) buffer, which is not a send.
//
// Only trailing newlines are trimmed: pasted code keeps its indentation, which
// matters as soon as the text reaches a harness.
func (m *Model) Take() (string, bool) {
	value := strings.TrimRight(m.ta.Value(), "\n")
	if strings.TrimSpace(value) == "" {
		return "", false
	}
	m.history = append(m.history, value)
	m.Reset()
	return value, true
}

// Restore puts a failed submission back into the editor without duplicating it
// in history. It refuses to overwrite text the user has started typing since.
func (m *Model) Restore(value string) {
	if value == "" || m.ta.Value() != "" {
		return
	}
	if n := len(m.history); n > 0 && m.history[n-1] == value {
		m.history = m.history[:n-1]
	}
	m.histCursor = len(m.history)
	m.SetValue(value)
}

// History returns a copy of the submitted history, oldest first.
func (m *Model) History() []string {
	out := make([]string, len(m.history))
	copy(out, m.history)
	return out
}

// View renders the editor.
func (m *Model) View() string { return m.ta.View() }
