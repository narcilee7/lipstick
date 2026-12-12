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
	"fmt"
	"strings"
	"time"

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

	// autoTheme is true when the caller did not pick a theme; the shell then
	// follows the terminal background reported by Bubble Tea.
	autoTheme bool
	dark      bool

	// renderTickPending is true while a streaming flush tick is in flight.
	renderTickPending bool

	showHelp bool
	showRule bool
}

// Minimum terminal size the full shell renders at. Below it the app shows a
// single-line notice instead of overflowing the screen.
const (
	minWidth  = 40
	minHeight = 12
)

// streamRenderInterval is how often streaming text is re-rendered. Deltas
// arrive faster than a terminal can usefully redraw; 20 fps keeps typing and
// scrolling responsive without re-parsing markdown per token.
const streamRenderInterval = 50 * time.Millisecond

var _ tea.Model = (*App)(nil)

// New builds the app shell.
func New(cfg Config) *App {
	autoTheme := cfg.Theme.Symbols.User == ""
	if autoTheme {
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
		autoTheme:  autoTheme,
		dark:       cfg.Theme.Dark,
	}
	a.status.Session = cfg.SessionID
	a.status.Harness = cfg.Harness
	a.status.Model = cfg.Model
	a.applyHelpStyles()
	return a
}

func (a *App) applyHelpStyles() {
	h := &a.help
	th := a.cfg.Theme
	h.Styles.ShortKey = th.Muted
	h.Styles.ShortDesc = th.Help
	h.Styles.ShortSeparator = th.Help
	h.Styles.FullKey = th.Muted
	h.Styles.FullDesc = th.Help
	h.Styles.FullSeparator = th.Help
	h.Styles.Ellipsis = th.Help
}

// setTheme restyles every component in place. Transcript items, composer text
// and approval state survive.
func (a *App) setTheme(th theme.Theme) {
	a.cfg.Theme = th
	a.dark = th.Dark
	a.transcript.SetTheme(th)
	a.composer.SetTheme(th)
	a.approval.SetTheme(th)
	a.status.SetTheme(th)
	a.applyHelpStyles()
	a.layout()
}

// Transcript exposes the conversation projection (host inspection and tests).
func (a *App) Transcript() *transcript.Transcript { return a.transcript }

// Status exposes the status bar model.
func (a *App) Status() *status.Model { return a.status }

// Approval exposes the approval panel (host and tests inspect selection here).
func (a *App) Approval() *approval.Panel { return a.approval }

// Composer exposes the input model (host and tests inspect drafts here).
func (a *App) Composer() *composer.Model { return a.composer }

// Init implements tea.Model.
func (a *App) Init() tea.Cmd {
	cmds := []tea.Cmd{a.composer.Focus(), a.status.StartSpinner(), a.waitForEvent()}
	if a.autoTheme {
		cmds = append(cmds, tea.RequestBackgroundColor)
	}
	return tea.Batch(cmds...)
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

	case tea.BackgroundColorMsg:
		if a.autoTheme && msg.IsDark() != a.dark {
			a.setTheme(theme.New(msg.IsDark()))
		}
		return a, nil

	case streamTickMsg:
		// Render pending deltas, then keep ticking while work is in flight.
		a.transcript.Flush()
		if a.status.Busy() {
			return a, a.streamTick()
		}
		a.renderTickPending = false
		return a, nil

	case streamClosedMsg:
		a.settleApprovals()
		a.transcript.SetThrottled(false)
		a.transcript.AddNotice("event stream closed")
		a.status.State = status.Idle
		a.layout()
		return a, nil

	case spinner.TickMsg:
		a.layout()
		return a, a.status.Update(msg)

	case submitErrMsg:
		if msg.err != nil {
			// A failed submit must not eat the prompt: put it back so the
			// user can retry (or edit) instead of retyping.
			a.composer.Restore(msg.text)
			a.status.State = status.Errored
			a.status.Err = msg.err.Error()
			a.transcript.AddError(msg.err.Error())
			a.layout()
		}
		return a, nil

	case resolveErrMsg:
		if msg.err != nil {
			// Roll the optimistic decision back so the panel and the
			// transcript agree with the host again.
			a.transcript.UnresolveApproval(msg.req.ApprovalID)
			a.approval.Show(msg.req)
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
	if a.tooSmall() {
		notice := fmt.Sprintf("terminal too small: need %dx%d, have %dx%d", minWidth, minHeight, a.width, a.height)
		return tea.NewView(a.cfg.Theme.Notice.MaxWidth(max(a.width, 1)).MaxHeight(1).Render(notice))
	}

	parts := []string{a.status.View(), a.transcript.View()}
	if a.approval.Active() {
		parts = append(parts, a.approval.View())
	}
	if a.showRule {
		parts = append(parts, a.rule())
	}
	if a.showHelp {
		parts = append(parts, a.help.View(a.keys))
	}
	parts = append(parts, a.composer.View())
	return tea.NewView(lipgloss.JoinVertical(lipgloss.Left, parts...))
}

func (a *App) tooSmall() bool {
	return a.width > 0 && a.height > 0 && (a.width < minWidth || a.height < minHeight)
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

	a.transcript.Running = true

	in := protocol.Input{Messages: []protocol.Message{{Role: "user", Content: blocks}}}
	ctrl, sessionID, ctx := a.cfg.Controller, a.cfg.SessionID, a.cfg.Context
	return func() tea.Msg {
		if ctrl == nil {
			return submitErrMsg{text: text, err: errors.New("tui: no controller configured")}
		}
		return submitErrMsg{text: text, err: ctrl.Submit(ctx, sessionID, in)}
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
			return resolveErrMsg{req: req}
		}
		return resolveErrMsg{req: req, err: ctrl.Resolve(ctx, sessionID, req.ApprovalID, d, "user")}
	}
}

// --- events --------------------------------------------------------------

func (a *App) handleEvent(ev protocol.Event) tea.Cmd {
	a.transcript.Apply(ev)

	var cmds []tea.Cmd

	switch ev.Type {
	case protocol.EventTextDelta, protocol.EventThoughtDelta:
		// Streaming: hold renders until the tick so markdown is not
		// re-parsed per token.
		a.transcript.SetThrottled(true)
		if !a.renderTickPending {
			a.renderTickPending = true
			cmds = append(cmds, a.streamTick())
		}

	case protocol.EventToolCall, protocol.EventApprovalRequest, protocol.EventApprovalResolved,
		protocol.EventSystemInit, protocol.EventUsage:
		// Structural changes are rare; show them now.
		a.transcript.Flush()
	}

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
		a.transcript.SetThrottled(false)
		a.settleApprovals()
		a.status.State = status.Idle
		a.status.Progress = ""

	case protocol.EventSessionState:
		if a.status.State == status.Streaming || a.status.State == status.Tool {
			a.status.State = status.Idle
		}
		if p, ok := protocol.PayloadAs[protocol.SessionStatePayload](ev); ok && p.Kind == protocol.SessionSettled {
			a.transcript.SetThrottled(false)
			a.settleApprovals()
		}

	case protocol.EventError:
		a.status.State = status.Errored
		if p, ok := protocol.PayloadAs[protocol.ErrorPayload](ev); !ok || !p.Retryable {
			a.transcript.SetThrottled(false)
			a.settleApprovals()
		}
	}

	if a.status.State == status.Errored {
		a.status.Progress = ""
	} else {
		a.status.Err = ""
	}
	cmds = append(cmds, a.waitForEvent())
	return tea.Batch(cmds...)
}

// settleApprovals closes approvals whose run can no longer consume a decision.
// Without this the modal panel outlives the run and the input is stranded.
func (a *App) settleApprovals() {
	a.transcript.ClosePendingApprovals()
	a.approval.Dismiss()
	if a.status.State == status.WaitingApproval {
		a.status.State = status.Idle
	}
}

func (a *App) streamTick() tea.Cmd {
	return tea.Tick(streamRenderInterval, func(time.Time) tea.Msg {
		return streamTickMsg{}
	})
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

	if a.tooSmall() {
		a.showHelp, a.showRule = false, false
		a.transcript.SetSize(max(a.width, 1), 1)
		return
	}

	approvalH := 0
	if a.approval.Active() {
		approvalH = lipgloss.Height(a.approval.View())
	}
	composerH := a.composer.Height()

	// Chrome that is nice to have but must yield to the transcript.
	a.showRule = a.width >= 24
	a.showHelp = a.height >= 14

	reserved := func() int {
		n := 1 + composerH + approvalH
		if a.showRule {
			n++
		}
		if a.showHelp {
			n += lipgloss.Height(a.help.View(a.keys))
		}
		return n
	}

	transcriptH := a.height - reserved()
	if transcriptH < 1 {
		// Last resort on a short terminal: keep status, transcript,
		// approval and composer; drop the rule and help lines.
		a.showRule, a.showHelp = false, false
		transcriptH = a.height - reserved()
	}
	a.transcript.SetSize(a.width, max(transcriptH, 1))
}

func (a *App) rule() string {
	width := max(a.width, 1)
	return a.cfg.Theme.ComposerFrame.Render(strings.Repeat(a.cfg.Theme.Symbols.Separator, width))
}

// --- messages ------------------------------------------------------------

type submitErrMsg struct {
	text string
	err  error
}

type resolveErrMsg struct {
	req protocol.ApprovalRequestPayload
	err error
}

type streamTickMsg struct{}

type streamClosedMsg struct{}
