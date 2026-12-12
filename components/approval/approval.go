// Package approval is the action panel for a pending approval request. It is
// the interactive counterpart of the transcript's approval item: the
// transcript records what was asked, this panel collects the answer.
//
// The panel carries no policy. Which decisions are offered, and whether a
// decision is acceptable, is the host's call; the panel only maps keys to the
// canonical protocol.ApprovalDecision values.
package approval

import (
	"fmt"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lipstick-dev/lipstick/components/theme"
	"github.com/lipstick-dev/lipstick/protocol"
)

// Option is one answer the user can give. The order matches the numbered
// fallback the text-only channels use, so the same muscle memory works in the
// terminal and in IM.
type Option struct {
	Decision protocol.ApprovalDecision
	Label    string
	// Danger marks destructive answers; they render in the error color.
	Danger bool
}

// Options is the canonical answer set, in display order.
func Options() []Option {
	return []Option{
		{Decision: protocol.DecisionAllowOnce, Label: "allow once"},
		{Decision: protocol.DecisionAllowSession, Label: "allow session"},
		{Decision: protocol.DecisionDeny, Label: "deny", Danger: true},
		{Decision: protocol.DecisionCancel, Label: "cancel", Danger: true},
	}
}

// Panel is the approval UI. The zero value is not usable; build it with New.
type Panel struct {
	theme   theme.Theme
	options []Option
	cursor  int
	req     protocol.ApprovalRequestPayload
	active  bool
	width   int
}

// New builds an idle panel.
func New(th theme.Theme) *Panel {
	return &Panel{theme: th, options: Options()}
}

// Show activates the panel for a request, resetting the selection to the first
// option.
func (p *Panel) Show(req protocol.ApprovalRequestPayload) {
	p.req = req
	p.cursor = 0
	p.active = true
}

// Dismiss hides the panel without resolving anything.
func (p *Panel) Dismiss() { p.active = false }

// Active reports whether the panel is waiting for an answer.
func (p *Panel) Active() bool { return p.active }

// Request returns the pending request when active.
func (p *Panel) Request() (protocol.ApprovalRequestPayload, bool) {
	if !p.active {
		return protocol.ApprovalRequestPayload{}, false
	}
	return p.req, true
}

// SetTheme re-styles the panel (terminal background changed mid-session).
func (p *Panel) SetTheme(th theme.Theme) { p.theme = th }

// SetSize sets the render width.
func (p *Panel) SetSize(width int) { p.width = width }

// Select moves the selection by delta, wrapping around.
func (p *Panel) Select(delta int) {
	if !p.active || len(p.options) == 0 {
		return
	}
	p.cursor = (p.cursor + delta + len(p.options)) % len(p.options)
}

// Update handles one key and returns a decision when the user confirmed one.
// The caller resolves the approval through the host; the panel does not.
func (p *Panel) Update(msg tea.KeyPressMsg) (protocol.ApprovalDecision, bool) {
	if !p.active {
		return "", false
	}

	switch msg.String() {
	case "left", "shift+tab":
		p.Select(-1)
	case "right", "tab":
		p.Select(1)
	case "1", "a":
		return p.options[0].Decision, true
	case "2", "s":
		return p.options[1].Decision, true
	case "3", "d":
		return p.options[2].Decision, true
	case "4", "esc":
		return p.options[3].Decision, true
	case "enter":
		return p.options[p.cursor].Decision, true
	}
	return "", false
}

// View renders the action panel.
func (p *Panel) View() string {
	if !p.active {
		return ""
	}
	width := min(max(p.width-2, 16), 84)

	parts := make([]string, 0, len(p.options))
	for i, opt := range p.options {
		label := fmt.Sprintf("%d %s", i+1, opt.Label)
		switch {
		case i == p.cursor && opt.Danger:
			parts = append(parts, p.theme.ApprovalDanger.Render("["+label+"]"))
		case i == p.cursor:
			parts = append(parts, p.theme.ApprovalSelected.Render("["+label+"]"))
		default:
			parts = append(parts, p.theme.ApprovalOption.Render(" "+label+" "))
		}
	}

	// Narrow terminals cannot fit the action row on one line.
	options := lipgloss.JoinHorizontal(lipgloss.Top, parts...)
	if p.width < 56 {
		options = lipgloss.JoinVertical(lipgloss.Left, parts...)
	}
	hint := p.theme.ApprovalDone.Render("1-4 choose · ←/→ move · enter confirm · esc cancel")
	if p.width < 56 {
		hint = p.theme.ApprovalDone.Render("1-4 choose · ←→ move · enter · esc")
	}

	return p.theme.ApprovalFrame.Width(width).Render(options + "\n" + hint)
}
