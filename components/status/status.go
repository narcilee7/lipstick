// Package status renders the one-line session status bar: run state, harness,
// model, token usage and cost. It is a pure view over host-supplied facts; the
// spinner is bubbles'.
package status

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"github.com/lipstick-dev/lipstick/components/theme"
	"github.com/lipstick-dev/lipstick/protocol"
)

// State is the coarse run state shown on the bar.
type State string

const (
	Idle            State = "idle"
	Thinking        State = "thinking"
	Streaming       State = "streaming"
	Tool            State = "tool"
	WaitingApproval State = "waiting approval"
	Errored         State = "error"
)

// Busy reports whether the state represents work in flight.
func (s State) Busy() bool {
	switch s {
	case Thinking, Streaming, Tool:
		return true
	default:
		return false
	}
}

// Model is the status bar.
type Model struct {
	theme   theme.Theme
	spinner spinner.Model
	width   int

	Session string
	Harness string
	Model   string
	State   State
	Usage   protocol.UsagePayload
	// Progress is the latest ephemeral heartbeat, if any.
	Progress string
	// Err is the last error, shown until the next successful event.
	Err string
}

// New builds an idle status bar.
func New(th theme.Theme) *Model {
	return &Model{
		theme:   th,
		spinner: spinner.New(spinner.WithSpinner(spinner.Dot)),
		State:   Idle,
		width:   80,
	}
}

// SetTheme re-styles the bar (terminal background changed mid-session).
func (m *Model) SetTheme(th theme.Theme) {
	m.theme = th
	m.spinner.Style = th.StatusBusy
}

// SetSize sets the render width.
func (m *Model) SetSize(width int) { m.width = width }

// Busy reports whether work is in flight.
func (m *Model) Busy() bool { return m.State.Busy() }

// StartSpinner returns the command that begins the spinner animation. Call it
// once from Init; the returned tick messages must be fed back via Update.
func (m *Model) StartSpinner() tea.Cmd { return m.spinner.Tick }

// Update advances the spinner.
func (m *Model) Update(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	m.spinner, cmd = m.spinner.Update(msg)
	return cmd
}

// AddUsage accumulates a usage report.
func (m *Model) AddUsage(u protocol.UsagePayload) {
	m.Usage.InputTokens += u.InputTokens
	m.Usage.OutputTokens += u.OutputTokens
	m.Usage.CacheRead += u.CacheRead
	m.Usage.CacheWrite += u.CacheWrite
	m.Usage.CostUSD += u.CostUSD
}

// View renders one line, padded to the full width.
func (m *Model) View() string {
	var left string
	if m.State.Busy() {
		left = m.theme.StatusBusy.Render(m.spinner.View()+" "+string(m.State)) + " "
	} else if m.State == Errored {
		left = m.theme.StatusError.Render("✕ error") + " "
	} else {
		left = m.theme.StatusValue.Render(string(m.State)) + " "
	}

	var segments []string
	if m.Harness != "" {
		segments = append(segments, m.theme.StatusValue.Render(m.Harness))
	}
	if m.Model != "" {
		segments = append(segments, m.theme.StatusValue.Render(m.Model))
	}
	if m.Usage.InputTokens > 0 || m.Usage.OutputTokens > 0 {
		segments = append(segments, m.theme.StatusValue.Render(fmt.Sprintf(
			"%s in / %s out", compact(m.Usage.InputTokens), compact(m.Usage.OutputTokens))))
	}
	if m.Usage.CostUSD > 0 {
		segments = append(segments, m.theme.StatusValue.Render(fmt.Sprintf("$%.2f", m.Usage.CostUSD)))
	}
	if m.Err != "" {
		segments = append(segments, m.theme.StatusError.Render(firstLine(m.Err)))
	}
	if m.Progress != "" {
		segments = append(segments, m.theme.Muted.Render(m.Progress))
	}
	if m.Session != "" {
		segments = append(segments, m.theme.StatusKey.Render("session ")+m.theme.StatusValue.Render(m.Session))
	}

	line := left + strings.Join(segments, m.theme.StatusKey.Render("  ·  "))
	return m.theme.StatusBar.Width(m.width).MaxHeight(1).Render(line)
}

// compact renders token counts in the shortest honest form: 987, 12.3k, 1.4M.
func compact(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d", n)
	case n < 1_000_000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1000), ".0") + "k"
	default:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1_000_000), ".0") + "M"
	}
}

// firstLine keeps the status bar to one row.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
