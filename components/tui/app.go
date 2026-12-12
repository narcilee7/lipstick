// Package tui is the shell that composes the terminal components: status bar,
// transcript, approval panel and composer. It is a Bubble Tea model, so the
// same code renders in a real terminal, under `tea.WithInput` in a test, or as
// a plain byte stream when driven with a plain theme.
//
// The shell holds no agent logic. User intent is forwarded to a Controller —
// Submit, Interrupt, Resolve — implemented by the host; the host feeds the
// same protocol events the event log and the gateway see back through Events.
package tui

import (
	"context"
	"errors"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lipstick-dev/lipstick/components/approval"
	"github.com/lipstick-dev/lipstick/components/composer"
	"github.com/lipstick-dev/lipstick/components/status"
	"github.com/lipstick-dev/lipstick/components/theme"
	"github.com/lipstick-dev/lipstick/components/transcript"
	"github.com/lipstick-dev/lipstick/protocol"
)

// Controller is the host side of the TUI: what the shell can ask the host to
// do. It is deliberately small — everything else is observed through events.
type Controller interface {
	// Submit sends one user turn to the session.
	Submit(ctx context.Context, sessionID string, in protocol.Input) error
	// Interrupt asks the running turn to stop. A no-op is acceptable when no
	// run is active.
	Interrupt(ctx context.Context, sessionID string) error
	// Resolve answers an approval request.
	Resolve(ctx context.Context, sessionID, approvalID string, decision protocol.ApprovalDecision, reason string) error
}

// Config assembles an App. Theme is optional (a dark theme is used when the
// zero value is passed); Controller may be nil for a read-only view of events.
type Config struct {
	Theme      theme.Theme
	KeyMap     KeyMap
	Controller Controller
	// Events is the session event stream. The app re-arms a read after every
	// event until the channel closes.
	Events <-chan protocol.Event
	// Context bounds host calls. Defaults to context.Background.
	Context context.Context

	SessionID string
	Harness   string
	Model     string
	// Placeholder is the composer placeholder line.
	Placeholder string
}

// App is the Bubble Tea model.
type App struct {
	cfg  Config
	keys KeyMap

	transcript *transcript.Transcript
	composer   *composer.Model
	approval   *approval.Panel
	status     *status.Model
	help       help.Model

	width  int
	height int
}

var _ tea.Model = (*App)(nil)

// New builds the app shell.
func New(cfg Config) *App {
	if cfg.Theme.Symbols.User == "" {
		cfg.Theme = theme.New(true)
	}
	if cfg.KeyMap.Send.Keys() == nil {
		cfg.KeyMap = DefaultKeyMap()
	}
	if cfg.Context == nil {
		cfg.Context = context.Background()
	}

	a := &App{
		cfg:        cfg,
		keys:       cfg.KeyMap,
		transcript: transcript.New(cfg.Theme, 80, 20),
		composer:   composer.New(cfg.Theme, cfg.Placeholder),
		approval:   approval.New(cfg.Theme),
		status:     status.New(cfg.Theme),
		help:       help.New(),
	}
	a.status.Session = cfg.SessionID
	a.status.Harness = cfg.Harness
	a.status.Model = cfg.Model

	h := &a.help
	h.Styles.ShortKey = cfg.Theme.Muted
	h.Styles.ShortDesc = cfg.Theme.Help
	h.Styles.ShortSeparator = cfg.Theme.Help
	h.Styles.FullKey = cfg.Theme.Muted
	h.Styles.FullDesc = cfg.Theme.Help
	h.Styles.FullSeparator = cfg.Theme.Help
	h.Styles.Ellipsis = cfg.Theme.Help

	return a
}

// Transcript exposes the conversation projection (host inspection and tests).
func (a *App) Transcript() *transcript.Transcript { return a.transcript }

// Status exposes the status bar model.
func (a *App) Status() *status.Model { return a.status }

// Approval exposes the approval panel (host and tests inspect selection here).
func (a *App) Approval() *approval.Panel { return a.approval }

// Init implements tea.Model.
func (a *App) Init() tea.Cmd {
	return tea.Batch(a.composer.Focus(), a.status.StartSpinner(), a.waitForEvent())
}

// Update implements tea.Model.
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.width, a.height = msg.Width, msg.Height
		a.layout()
		return a, nil

	case tea.KeyPressMsg:
		return a, a.handleKey(msg)

	case protocol.Event:
		cmds := a.handleEvent(msg)
		a.layout()
		return a, cmds

	case streamClosedMsg:
		a.status.State = status.Idle
		a.transcript.AddNotice("event stream closed")
		a.layout()
		return a, nil

	case spinner.TickMsg:
		a.layout()
		return a, a.status.Update(msg)

	case submitErrMsg:
		if msg.err != nil {
			a.status.State = status.Errored
			a.status.Err = msg.err.Error()
			a.transcript.AddError(msg.err.Error())
			a.layout()
		}
		return a, nil
	}

	cmd := a.composer.Update(msg)
	a.layout()
	return a, cmd
}

// View implements tea.Model.
func (a *App) View() tea.View {
	parts := []string{a.status.View(), a.transcript.View()}
	if a.approval.Active() {
		parts = append(parts, a.approval.View())
	}
	parts = append(parts, a.rule(), a.help.View(a.keys), a.composer.View())
	return tea.NewView(lipgloss.JoinVertical(lipgloss.Left, parts...))
}

// --- input ---------------------------------------------------------------

func (a *App) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	// Ctrl+C is always authoritative: stop work first, quit only when idle.
	if msg.String() == "ctrl+c" || msg.String() == "ctrl+q" {
		if a.status.Busy() {
			return a.interrupt()
		}
		return tea.Quit
	}

	// An approval is modal: it owns the keys until it is answered.
	if a.approval.Active() {
		if decision, ok := a.approval.Update(msg); ok {
			return a.resolveApproval(decision)
		}
		return nil
	}

	switch {
	case key.Matches(msg, a.keys.PageUp):
		a.transcript.PageUp()
		return nil
	case key.Matches(msg, a.keys.PageDown):
		a.transcript.PageDown()
		return nil
	case key.Matches(msg, a.keys.ScrollUp):
		a.transcript.ScrollUp(1)
		return nil
	case key.Matches(msg, a.keys.ScrollDown):
		a.transcript.ScrollDown(1)
		return nil
	case key.Matches(msg, a.keys.ScrollTail):
		a.transcript.ScrollToTail()
		return nil
	case key.Matches(msg, a.keys.Help):
		a.help.ShowAll = !a.help.ShowAll
		a.layout()
		return nil
	case key.Matches(msg, a.keys.Send):
		return a.submit()
	case key.Matches(msg, a.keys.Interrupt) && a.status.Busy():
		return a.interrupt()
	}

	cmd := a.composer.Update(msg)
	a.layout()
	return cmd
}

func (a *App) submit() tea.Cmd {
	text, ok := a.composer.Take()
	if !ok {
		return nil
	}
	blocks := []protocol.Block{{Type: protocol.BlockText, Text: text}}
	a.transcript.AddUser(blocks)
	a.status.State = status.Thinking
	a.status.Err = ""
	a.transcript.ScrollToTail()
	a.layout()

	in := protocol.Input{Messages: []protocol.Message{{Role: "user", Content: blocks}}}
	ctrl, sessionID, ctx := a.cfg.Controller, a.cfg.SessionID, a.cfg.Context
	return func() tea.Msg {
		if ctrl == nil {
			return submitErrMsg{err: errors.New("tui: no controller configured")}
		}
		return submitErrMsg{err: ctrl.Submit(ctx, sessionID, in)}
	}
}

func (a *App) interrupt() tea.Cmd {
	ctrl, sessionID, ctx := a.cfg.Controller, a.cfg.SessionID, a.cfg.Context
	return func() tea.Msg {
		if ctrl == nil {
			return submitErrMsg{}
		}
		return submitErrMsg{err: ctrl.Interrupt(ctx, sessionID)}
	}
}

func (a *App) resolveApproval(d protocol.ApprovalDecision) tea.Cmd {
	req, ok := a.approval.Request()
	if !ok {
		return nil
	}
	a.approval.Dismiss()
	// Settle the transcript immediately; the authoritative
	// approval_resolved event is idempotent with respect to this.
	a.transcript.ResolveApproval(req.ApprovalID, d)
	a.status.State = status.Thinking

	ctrl, sessionID, ctx := a.cfg.Controller, a.cfg.SessionID, a.cfg.Context
	return func() tea.Msg {
		if ctrl == nil {
			return submitErrMsg{}
		}
		return submitErrMsg{err: ctrl.Resolve(ctx, sessionID, req.ApprovalID, d, "user")}
	}
}

// --- events --------------------------------------------------------------

func (a *App) handleEvent(ev protocol.Event) tea.Cmd {
	a.transcript.Apply(ev)

	switch ev.Type {
	case protocol.EventSystemInit:
		if p, ok := protocol.PayloadAs[protocol.SystemInitPayload](ev); ok {
			if a.status.Harness == "" {
				a.status.Harness = p.Harness
			}
			if a.status.Model == "" {
				a.status.Model = p.Model
			}
		}

	case protocol.EventTextDelta:
		a.status.State = status.Streaming

	case protocol.EventThoughtDelta:
		a.status.State = status.Thinking

	case protocol.EventToolCall:
		a.status.State = status.Tool

	case protocol.EventProgress:
		a.status.Progress = a.transcript.Progress

	case protocol.EventUsage:
		a.status.Usage = a.transcript.LastUsage

	case protocol.EventApprovalRequest:
		if req, ok := a.transcript.PendingApproval(); ok {
			a.approval.Show(req)
			a.status.State = status.WaitingApproval
		}

	case protocol.EventApprovalResolved:
		if req, ok := a.approval.Request(); ok && req.ApprovalID == approvalID(ev) {
			a.approval.Dismiss()
		}
		if req, ok := a.transcript.PendingApproval(); ok {
			a.approval.Show(req)
		} else {
			a.status.State = status.Thinking
		}

	case protocol.EventTurnCompleted:
		a.status.State = status.Idle
		a.status.Progress = ""

	case protocol.EventSessionState:
		if a.status.State == status.Streaming || a.status.State == status.Tool {
			a.status.State = status.Idle
		}

	case protocol.EventError:
		a.status.State = status.Errored
	}

	if a.status.State == status.Errored {
		a.status.Progress = ""
	} else {
		a.status.Err = ""
	}
	return a.waitForEvent()
}

func approvalID(ev protocol.Event) string {
	if p, ok := protocol.PayloadAs[protocol.ApprovalResolvedPayload](ev); ok {
		return p.ApprovalID
	}
	return ""
}

func (a *App) waitForEvent() tea.Cmd {
	ch := a.cfg.Events
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return streamClosedMsg{}
		}
		return ev
	}
}

// --- layout --------------------------------------------------------------

func (a *App) layout() {
	if a.width <= 0 || a.height <= 0 {
		return
	}
	a.status.SetSize(a.width)
	a.approval.SetSize(a.width)
	a.composer.SetSize(a.width - 2)
	a.help.SetWidth(a.width)

	// status(1) + approval(?) + rule(1) + help(?) + composer(?)
	reserved := 1 + 1 + lipgloss.Height(a.help.View(a.keys)) + a.composer.Height()
	if a.approval.Active() {
		reserved += lipgloss.Height(a.approval.View())
	}
	a.transcript.SetSize(a.width, max(a.height-reserved, 1))
}

func (a *App) rule() string {
	width := max(a.width, 1)
	return a.cfg.Theme.ComposerFrame.Render(strings.Repeat(a.cfg.Theme.Symbols.Separator, width))
}

// --- messages ------------------------------------------------------------

type submitErrMsg struct{ err error }

type streamClosedMsg struct{}
