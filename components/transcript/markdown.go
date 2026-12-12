package transcript

import (
	"strings"

	"charm.land/glamour/v2"
)

// markdownRenderer wraps glamour so transcript items can be styled as markdown
// without every renderer knowing about term widths. glamour's renderer embeds
// the word-wrap width, so it is rebuilt when the width changes.
type markdownRenderer struct {
	renderer *glamour.TermRenderer
	width    int
	dark     bool
	enabled  bool
}

func newMarkdownRenderer(enabled, dark bool, width int) *markdownRenderer {
	m := &markdownRenderer{width: width, dark: dark, enabled: enabled}
	if enabled {
		m.rebuild()
	}
	return m
}

func (m *markdownRenderer) SetSize(width int) {
	if width == m.width {
		return
	}
	m.width = width
	if m.enabled {
		m.renderer = nil
	}
}

func (m *markdownRenderer) rebuild() {
	style := "light"
	if m.dark {
		style = "dark"
	}
	r, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle(style),
		glamour.WithWordWrap(max(m.width, 20)),
		glamour.WithPreservedNewLines(),
	)
	if err != nil {
		// A broken style is not worth failing a render for: plain text still
		// shows the model's answer.
		m.renderer = nil
		return
	}
	m.renderer = r
}

// Render styles text as markdown. Unknown or broken input falls back to the
// source unchanged.
func (m *markdownRenderer) Render(src string) string {
	if m == nil || !m.enabled {
		return src
	}
	if m.renderer == nil {
		m.rebuild()
		if m.renderer == nil {
			return src
		}
	}
	out, err := m.renderer.Render(src)
	if err != nil {
		return src
	}
	// glamour pads the document; the transcript controls spacing.
	return strings.Trim(out, "\n")
}
