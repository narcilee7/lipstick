package tui

import (
	"context"
	"image/color"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lipstick-dev/lipstick/components/theme"
	"github.com/lipstick-dev/lipstick/components/transcript"
	"github.com/lipstick-dev/lipstick/protocol"
)

type fakeController struct {
	submitted  []protocol.Input
	interrupt  int
	decisions  []protocol.ApprovalDecision
	approval   string
	err        error
	resolveErr error
}

func (f *fakeController) Submit(_ context.Context, _ string, in protocol.Input) error {
	f.submitted = append(f.submitted, in)
	return f.err
}

func (f *fakeController) Interrupt(context.Context, string) error {
	f.interrupt++
	return f.err
}

func (f *fakeController) Resolve(_ context.Context, _, approvalID string, d protocol.ApprovalDecision, _ string) error {
	f.approval = approvalID
	f.decisions = append(f.decisions, d)
	return f.resolveErr
}

func newTestApp(ctrl Controller) *App {
	a := New(Config{Theme: theme.Plain(), Controller: ctrl})
	update(a, tea.WindowSizeMsg{Width: 80, Height: 24})
	return a
}

func update(a *App, msg tea.Msg) tea.Cmd {
	_, cmd := a.Update(msg)
	return cmd
}

func typeText(a *App, s string) {
	for _, r := range s {
		update(a, tea.KeyPressMsg(tea.Key{Text: string(r), Code: r}))
	}
}

func enter() tea.KeyPressMsg {
	return tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})
}

func run(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	return cmd()
}

func TestSubmitForwardsTurnAndEchoes(t *testing.T) {
	ctrl := &fakeController{}
	a := newTestApp(ctrl)

	typeText(a, "hello agent")
	run(t, update(a, enter()))

	if len(ctrl.submitted) != 1 {
		t.Fatalf("submitted = %d, want 1", len(ctrl.submitted))
	}
	msg := ctrl.submitted[0].Messages[0]
	if msg.Role != "user" || msg.Content[0].Text != "hello agent" {
		t.Fatalf("input = %+v", msg)
	}

	items := a.Transcript().Items()
	if len(items) != 1 || items[0].Kind != transcript.ItemUser || items[0].Text != "hello agent" {
		t.Fatalf("transcript = %+v", items)
	}
	if got := a.Status().State; got != "thinking" {
		t.Fatalf("state = %q, want thinking", got)
	}
}

func TestEmptySubmitIsIgnored(t *testing.T) {
	ctrl := &fakeController{}
	a := newTestApp(ctrl)

	if cmd := update(a, enter()); cmd != nil {
		t.Fatal("empty submit returned a command")
	}
	if len(ctrl.submitted) != 0 {
		t.Fatalf("submitted = %d, want 0", len(ctrl.submitted))
	}
}

func TestApprovalIsModalAndResolves(t *testing.T) {
	ctrl := &fakeController{}
	a := newTestApp(ctrl)

	update(a, protocol.Event{
		Type:    protocol.EventApprovalRequest,
		Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap-1", Kind: protocol.ApprovalToolCall, Title: "run tests"},
	})
	if !a.Approval().Active() {
		t.Fatal("approval panel did not open")
	}

	// While modal, typing must not reach the composer.
	typeText(a, "xyz")
	run(t, update(a, tea.KeyPressMsg(tea.Key{Text: "2", Code: '2'})))

	if len(ctrl.decisions) != 1 || ctrl.decisions[0] != protocol.DecisionAllowSession {
		t.Fatalf("decisions = %v", ctrl.decisions)
	}
	if ctrl.approval != "ap-1" {
		t.Fatalf("approval id = %q", ctrl.approval)
	}
	if a.Approval().Active() {
		t.Fatal("panel still active after decision")
	}
	if it := a.Transcript().Items()[0]; !it.Resolved || it.Decision != protocol.DecisionAllowSession {
		t.Fatalf("approval item = %+v", it)
	}
}

func TestEventsRenderAndUpdateStatus(t *testing.T) {
	a := newTestApp(nil)

	update(a, protocol.Event{Type: protocol.EventSystemInit, Payload: protocol.SystemInitPayload{
		Harness: "pi", HarnessVersion: "1.0", Model: "m1",
	}})
	update(a, protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "hello from the agent"}})
	update(a, protocol.Event{Type: protocol.EventUsage, Payload: protocol.UsagePayload{InputTokens: 1200, OutputTokens: 34, CostUSD: 0.02}})

	view := a.View().Content
	for _, want := range []string{"hello from the agent", "pi", "m1", "1.2k", "$0.02"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
}

func TestInterruptKeyStopsBusyRun(t *testing.T) {
	ctrl := &fakeController{}
	a := newTestApp(ctrl)
	update(a, protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "x"}})

	run(t, update(a, tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc})))
	if ctrl.interrupt != 1 {
		t.Fatalf("interrupt = %d, want 1", ctrl.interrupt)
	}
}

func TestStreamCloseAddsNotice(t *testing.T) {
	events := make(chan protocol.Event, 1)
	a := New(Config{Theme: theme.Plain(), Events: events})
	update(a, tea.WindowSizeMsg{Width: 80, Height: 24})

	close(events)
	// Drive the close through Update rather than relying on Init ordering.
	update(a, streamClosedMsg{})

	if !strings.Contains(a.View().Content, "event stream closed") {
		t.Fatal("missing stream-closed notice")
	}
}

func TestScrollKeysDetachFromTail(t *testing.T) {
	a := newTestApp(nil)
	for i := 0; i < 40; i++ {
		update(a, protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: strings.Repeat("word ", 20) + "\n"}})
	}
	if !a.Transcript().Following() {
		t.Fatal("expected to follow the tail")
	}
	update(a, tea.KeyPressMsg(tea.Key{Code: tea.KeyPgUp}))
	if a.Transcript().Following() {
		t.Fatal("pgup must detach from the tail")
	}
}

func TestQuitAndInterruptKeys(t *testing.T) {
	a := newTestApp(nil)
	if cmd := update(a, tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl})); cmd == nil {
		t.Fatal("ctrl+c while idle must quit")
	}

	ctrl := &fakeController{}
	b := newTestApp(ctrl)
	update(b, protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "x"}})
	run(t, update(b, tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl})))
	if ctrl.interrupt != 1 {
		t.Fatalf("interrupt = %d, want 1", ctrl.interrupt)
	}
}

func TestHelpToggleDoesNotPanic(t *testing.T) {
	a := newTestApp(nil)
	for i := 0; i < 2; i++ {
		update(a, tea.KeyPressMsg(tea.Key{Code: 'g', Mod: tea.ModCtrl}))
	}
	if !strings.Contains(a.View().Content, "enter") {
		t.Fatal("help not rendered")
	}
}

func TestApprovalResolvedEventDismissesPanel(t *testing.T) {
	a := newTestApp(nil)
	update(a, protocol.Event{Type: protocol.EventApprovalRequest, Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap-9", Title: "x"}})
	update(a, protocol.Event{Type: protocol.EventApprovalResolved, Payload: protocol.ApprovalResolvedPayload{ApprovalID: "ap-9", Decision: protocol.DecisionDeny}})

	if a.Approval().Active() {
		t.Fatal("panel still active after approval_resolved")
	}
	if got := a.Status().State; got != "thinking" {
		t.Fatalf("state = %q", got)
	}
}

func TestSubmitErrorSurfaces(t *testing.T) {
	ctrl := &fakeController{err: context.DeadlineExceeded}
	a := newTestApp(ctrl)
	typeText(a, "hi")
	msg := run(t, update(a, enter()))
	update(a, msg)

	if got := a.Status().State; got != "error" {
		t.Fatalf("state = %q, want error", got)
	}
	if !strings.Contains(a.View().Content, context.DeadlineExceeded.Error()) {
		t.Fatal("error not rendered")
	}
}

func TestSubmitErrorRestoresDraft(t *testing.T) {
	ctrl := &fakeController{err: context.DeadlineExceeded}
	a := newTestApp(ctrl)
	typeText(a, "keep me")
	msg := run(t, update(a, enter()))
	update(a, msg)

	// The failed prompt is back in the editor, and history does not carry it.
	if got := a.composer.Value(); got != "keep me" {
		t.Fatalf("draft = %q, want restored text", got)
	}
	if h := a.composer.History(); len(h) != 0 {
		t.Fatalf("failed submit stayed in history: %v", h)
	}
}

func TestResolveFailureRollsBack(t *testing.T) {
	ctrl := &fakeController{resolveErr: context.DeadlineExceeded}
	a := newTestApp(ctrl)
	update(a, protocol.Event{Type: protocol.EventApprovalRequest, Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap-7", Title: "x"}})

	msg := run(t, update(a, tea.KeyPressMsg(tea.Key{Text: "3", Code: '3'})))
	update(a, msg)

	if !a.Approval().Active() {
		t.Fatal("panel did not reopen after a failed resolve")
	}
	if req, ok := a.Approval().Request(); !ok || req.ApprovalID != "ap-7" {
		t.Fatalf("panel request = %+v, %v", req, ok)
	}
	if it := a.Transcript().Items()[0]; it.Resolved {
		t.Fatalf("item stayed optimistically resolved: %+v", it)
	}
	if !strings.Contains(a.View().Content, context.DeadlineExceeded.Error()) {
		t.Fatal("resolve error not rendered")
	}
}

func TestTurnCompletedClosesDanglingApproval(t *testing.T) {
	a := newTestApp(nil)
	update(a, protocol.Event{Type: protocol.EventApprovalRequest, Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap-3", Title: "x"}})
	update(a, protocol.Event{Type: protocol.EventTurnCompleted, Payload: protocol.TurnCompletedPayload{StopReason: "canceled"}})

	if a.Approval().Active() {
		t.Fatal("panel outlived the run")
	}
	if it := a.Transcript().Items()[0]; !it.Resolved || it.Decision != protocol.DecisionCancel {
		t.Fatalf("dangling approval not canceled: %+v", it)
	}
	if got := a.Status().State; got != "idle" {
		t.Fatalf("state = %q, want idle", got)
	}
}

func TestSettledSessionClosesDanglingApproval(t *testing.T) {
	a := newTestApp(nil)
	update(a, protocol.Event{Type: protocol.EventApprovalRequest, Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap-4"}})
	update(a, protocol.Event{Type: protocol.EventSessionState, Payload: protocol.SessionStatePayload{Kind: protocol.SessionSettled}})

	if a.Approval().Active() {
		t.Fatal("panel outlived the session")
	}
}

func TestStreamingIsThrottledUntilTick(t *testing.T) {
	a := newTestApp(nil)
	update(a, protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "hello stream"}})

	if strings.Contains(a.View().Content, "hello stream") {
		t.Fatal("stream rendered before the flush tick")
	}
	update(a, streamTickMsg{})
	if !strings.Contains(a.View().Content, "hello stream") {
		t.Fatal("stream not rendered after the flush tick")
	}
}

func TestStructuralEventFlushesImmediately(t *testing.T) {
	a := newTestApp(nil)
	update(a, protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "before tool"}})
	update(a, protocol.Event{Type: protocol.EventToolCall, Payload: protocol.ToolCallPayload{ToolCallID: "t1", Name: "run", Status: protocol.ToolCallStarted}})

	if !strings.Contains(a.View().Content, "before tool") {
		t.Fatal("tool call did not flush pending text")
	}
}

func TestAutoThemeFollowsTerminalBackground(t *testing.T) {
	a := New(Config{}) // no theme: auto
	if !a.dark {
		t.Fatal("auto theme should start dark")
	}
	update(a, tea.BackgroundColorMsg{Color: color.RGBA{R: 255, G: 255, B: 255, A: 255}})
	if a.dark {
		t.Fatal("auto theme did not switch to light")
	}

	// An explicit theme is not overridden.
	b := New(Config{Theme: theme.Plain()})
	b.cfg.Theme = theme.Plain()
	update(b, tea.BackgroundColorMsg{Color: color.RGBA{A: 255}})
	if !b.cfg.Theme.IsPlain() {
		t.Fatal("explicit theme was overridden")
	}
}

func TestInitArmsEventRead(t *testing.T) {
	events := make(chan protocol.Event, 1)
	events <- protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "from channel"}}

	a := New(Config{Theme: theme.Plain(), Events: events})
	cmd := a.Init()
	if cmd == nil {
		t.Fatal("Init returned no command")
	}
}

func TestNilControllerIsSafe(t *testing.T) {
	a := newTestApp(nil)
	update(a, protocol.Event{Type: protocol.EventApprovalRequest, Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap-1"}})
	run(t, update(a, tea.KeyPressMsg(tea.Key{Text: "1", Code: '1'})))
	if !strings.Contains(a.View().Content, "allow_once") {
		t.Fatal("optimistic resolution missing")
	}
}

func maxLineWidth(s string) int {
	width := 0
	for _, line := range strings.Split(s, "\n") {
		width = max(width, lipgloss.Width(line))
	}
	return width
}

func TestFrameNeverExceedsTerminal(t *testing.T) {
	sizes := [][2]int{{80, 24}, {60, 16}, {40, 12}, {40, 10}, {30, 10}, {20, 8}}
	for _, size := range sizes {
		a := New(Config{Theme: theme.Plain()})
		update(a, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		update(a, protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "streaming text"}})
		update(a, protocol.Event{Type: protocol.EventApprovalRequest, Payload: protocol.ApprovalRequestPayload{
			ApprovalID: "ap-1", Kind: protocol.ApprovalCommandExecution, Title: "rm -rf dist",
		}})

		frame := a.View().Content
		if w, h := maxLineWidth(frame), lipgloss.Height(frame); w > size[0] || h > size[1] {
			t.Fatalf("size %v rendered %dx%d:\n%s", size, w, h, frame)
		}
	}
}

func TestWideCharactersStayWithinWidth(t *testing.T) {
	a := New(Config{Theme: theme.Plain()})
	update(a, tea.WindowSizeMsg{Width: 40, Height: 14})
	update(a, protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{
		Delta: strings.Repeat("你好世界 ", 12),
	}})
	update(a, streamTickMsg{})

	frame := a.View().Content
	if w := maxLineWidth(frame); w > 40 {
		t.Fatalf("wide characters overflowed: width %d\n%s", w, frame)
	}
	if !strings.Contains(frame, "你好世界") {
		t.Fatal("wide text missing from the frame")
	}
}
