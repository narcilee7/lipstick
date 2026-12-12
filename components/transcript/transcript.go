// Package transcript is the conversation surface of the TUI: a projection of
// protocol events into display items, rendered through a scrolling viewport.
//
// It owns no transport and no policy. Text deltas coalesce into one assistant
// item, tool calls upsert by tool_call_id, approvals close on
// approval_resolved — the same semantics the event log and the gateway use, so
// a live stream and a replay of the same session render the same timeline.
package transcript

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/viewport"
	"charm.land/lipgloss/v2"

	"github.com/lipstick-dev/lipstick/components/theme"
	"github.com/lipstick-dev/lipstick/protocol"
)

// ItemKind classifies one entry in the transcript.
type ItemKind uint8

const (
	ItemUser ItemKind = iota
	ItemAssistant
	ItemThought
	ItemTool
	ItemApproval
	ItemError
	ItemNotice
)

func (k ItemKind) String() string {
	switch k {
	case ItemUser:
		return "user"
	case ItemAssistant:
		return "assistant"
	case ItemThought:
		return "thought"
	case ItemTool:
		return "tool"
	case ItemApproval:
		return "approval"
	case ItemError:
		return "error"
	case ItemNotice:
		return "notice"
	default:
		return "unknown"
	}
}

// Item is one renderable entry. Tool and Approval carry their domain payloads
// verbatim; the renderer reads them, the transcript never rewrites them.
type Item struct {
	Kind ItemKind
	// ID is the stable identity for upserts: tool_call_id for tools,
	// approval_id for approvals. Empty for streaming and notice items.
	ID string

	Text     string
	Tool     protocol.ToolCallPayload
	Approval protocol.ApprovalRequestPayload
	Decision protocol.ApprovalDecision
	Resolved bool
	At       time.Time

	// rev increments on every mutation so the render cache can be per item.
	rev int
}

// Transcript is the event-driven item list plus its viewport.
type Transcript struct {
	theme theme.Theme
	md    *markdownRenderer
	vp    viewport.Model

	width  int
	height int

	items         []Item
	toolIndex     map[string]int
	approvalIndex map[string]int
	// live is the index of the item currently receiving text/thought deltas,
	// or -1 when no stream is open.
	live int

	rendered      []string
	renderedRev   []int
	renderedWidth int
	dirty         bool
	// throttled keeps View() on the last rendered frame while high-frequency
	// deltas arrive; Flush renders on the app's tick.
	throttled bool

	follow    bool
	Running   bool
	Progress  string
	LastUsage protocol.UsagePayload
}

// New builds a transcript. Markdown is enabled unless the theme is the plain
// (no-color) one, because glamour's output would otherwise introduce escape
// sequences into what is meant to be deterministic plain text.
func New(th theme.Theme, width, height int) *Transcript {
	vp := viewport.New()
	vp.SoftWrap = true
	vp.MouseWheelEnabled = true
	// FillHeight keeps the layout stable: the transcript always occupies its
	// full allotted rows instead of collapsing when content is short.
	vp.FillHeight = true

	t := &Transcript{
		theme:         th,
		md:            newMarkdownRenderer(!th.IsPlain(), th.Dark, width),
		vp:            vp,
		width:         width,
		height:        height,
		toolIndex:     make(map[string]int),
		approvalIndex: make(map[string]int),
		live:          -1,
		follow:        true,
		dirty:         true,
	}
	t.applySize()
	return t
}

// SetSize resizes the viewport. The render cache is width-keyed and rebuilt on
// the next view when the width actually changed.
func (t *Transcript) SetSize(width, height int) {
	if width == t.width && height == t.height {
		return
	}
	t.width, t.height = width, height
	t.md.SetSize(width)
	t.applySize()
}

// SetTheme re-styles the transcript in place; items and scroll position
// survive a theme swap (terminal background changed mid-session).
func (t *Transcript) SetTheme(th theme.Theme) {
	t.theme = th
	t.md = newMarkdownRenderer(!th.IsPlain(), th.Dark, t.width)
	t.invalidateAll()
}

// SetThrottled switches between rendering every event (replay, structural
// changes) and rendering on Flush (streaming).
func (t *Transcript) SetThrottled(on bool) {
	t.throttled = on
}

// Flush renders pending changes. Call it from the app's stream tick.
func (t *Transcript) Flush() {
	t.render(true)
}

func (t *Transcript) invalidateAll() {
	t.dirty = true
	t.renderedWidth = -1
}

func (t *Transcript) applySize() {
	t.vp.SetWidth(max(t.width, 1))
	t.vp.SetHeight(max(t.height, 1))
}

// Items returns a copy of the current item list (tests and host inspection).
func (t *Transcript) Items() []Item {
	out := make([]Item, len(t.items))
	copy(out, t.items)
	return out
}

// AddUser echoes a submitted input into the transcript.
func (t *Transcript) AddUser(blocks []protocol.Block) {
	t.closeLive()
	t.items = append(t.items, Item{
		Kind: ItemUser,
		Text: blocksText(blocks),
		At:   time.Now(),
		rev:  1,
	})
	t.invalidate(len(t.items) - 1)
}

// Apply folds one protocol event into the transcript. It reports whether the
// visible state changed.
func (t *Transcript) Apply(ev protocol.Event) bool {
	switch ev.Type {
	case protocol.EventTextDelta:
		p, ok := protocol.PayloadAs[protocol.TextDeltaPayload](ev)
		if !ok || p.Delta == "" {
			return false
		}
		t.appendDelta(ItemAssistant, p.Delta)
		return true

	case protocol.EventThoughtDelta:
		p, ok := protocol.PayloadAs[protocol.TextDeltaPayload](ev)
		if !ok || p.Delta == "" {
			return false
		}
		t.appendDelta(ItemThought, p.Delta)
		return true

	case protocol.EventToolCall:
		p, ok := protocol.PayloadAs[protocol.ToolCallPayload](ev)
		if !ok || p.ToolCallID == "" {
			return false
		}
		t.upsertTool(p)
		return true

	case protocol.EventApprovalRequest:
		p, ok := protocol.PayloadAs[protocol.ApprovalRequestPayload](ev)
		if !ok || p.ApprovalID == "" {
			return false
		}
		t.addApproval(p)
		return true

	case protocol.EventApprovalResolved:
		p, ok := protocol.PayloadAs[protocol.ApprovalResolvedPayload](ev)
		if !ok {
			return false
		}
		return t.resolveApproval(p.ApprovalID, p.Decision)

	case protocol.EventError:
		p, ok := protocol.PayloadAs[protocol.ErrorPayload](ev)
		if !ok || p.Message == "" {
			return false
		}
		t.push(Item{Kind: ItemError, Text: p.Message})
		return true

	case protocol.EventSystemInit:
		p, ok := protocol.PayloadAs[protocol.SystemInitPayload](ev)
		if !ok {
			return false
		}
		t.push(Item{Kind: ItemNotice, Text: systemInitText(p)})
		return true

	case protocol.EventSessionState:
		p, ok := protocol.PayloadAs[protocol.SessionStatePayload](ev)
		if !ok {
			return false
		}
		text := string(p.Kind)
		if p.Detail != "" {
			text += ": " + p.Detail
		}
		if p.Kind == protocol.SessionSettled {
			t.closeLive()
			t.Running = false
		}
		t.push(Item{Kind: ItemNotice, Text: "session " + text})
		return true

	case protocol.EventTurnCompleted:
		p, _ := protocol.PayloadAs[protocol.TurnCompletedPayload](ev)
		t.closeLive()
		t.Running = false
		t.Progress = ""
		label := "turn complete"
		if p.StopReason != "" {
			label += " (" + p.StopReason + ")"
		}
		t.push(Item{Kind: ItemNotice, Text: label})
		return true

	case protocol.EventUsage:
		if p, ok := protocol.PayloadAs[protocol.UsagePayload](ev); ok {
			t.LastUsage = p
			return true
		}
		return false

	case protocol.EventProgress:
		// Progress is a heartbeat, not history: it is shown by the status bar
		// and disappears with the next event.
		if p, ok := protocol.PayloadAs[protocol.ProgressPayload](ev); ok {
			t.Progress = p.Message
			return true
		}
		return false

	default:
		return false
	}
}

// PendingApproval returns the newest unresolved approval, if any.
func (t *Transcript) PendingApproval() (protocol.ApprovalRequestPayload, bool) {
	for i := len(t.items) - 1; i >= 0; i-- {
		it := &t.items[i]
		if it.Kind == ItemApproval && !it.Resolved {
			return it.Approval, true
		}
	}
	return protocol.ApprovalRequestPayload{}, false
}

// ResolveApproval records a decision locally so the UI settles immediately.
// The authoritative approval_resolved event is idempotent with respect to
// this, so replay converges on the same state.
func (t *Transcript) ResolveApproval(approvalID string, d protocol.ApprovalDecision) bool {
	return t.resolveApproval(approvalID, d)
}

// UnresolveApproval rolls back an optimistic decision whose host call failed,
// so the item and the panel agree again.
func (t *Transcript) UnresolveApproval(approvalID string) bool {
	i, ok := t.approvalIndex[approvalID]
	if !ok || !t.items[i].Resolved {
		return false
	}
	t.items[i].Resolved = false
	t.items[i].Decision = ""
	t.items[i].rev++
	t.invalidate(i)
	return true
}

// ClosePendingApprovals cancels every unresolved approval. The run that asked
// cannot accept a decision anymore (it ended, settled or errored), so leaving
// the panel modal would strand the input.
func (t *Transcript) ClosePendingApprovals() int {
	n := 0
	for i := range t.items {
		it := &t.items[i]
		if it.Kind != ItemApproval || it.Resolved {
			continue
		}
		it.Resolved = true
		it.Decision = protocol.DecisionCancel
		it.rev++
		t.invalidate(i)
		n++
	}
	return n
}

func (t *Transcript) resolveApproval(id string, d protocol.ApprovalDecision) bool {
	if id == "" {
		return false
	}
	i, ok := t.approvalIndex[id]
	if !ok {
		return false
	}
	if t.items[i].Resolved && t.items[i].Decision == d {
		return false
	}
	t.items[i].Resolved = true
	t.items[i].Decision = d
	t.items[i].rev++
	t.invalidate(i)
	return true
}

func (t *Transcript) appendDelta(kind ItemKind, delta string) {
	if t.live >= 0 && t.live < len(t.items) && t.items[t.live].Kind == kind {
		t.items[t.live].Text += delta
		t.items[t.live].rev++
		t.invalidate(t.live)
		return
	}
	t.push(Item{Kind: kind, Text: delta})
	t.live = len(t.items) - 1
}

func (t *Transcript) upsertTool(p protocol.ToolCallPayload) {
	t.closeLive()
	if i, ok := t.toolIndex[p.ToolCallID]; ok {
		// Later events may omit fields the earlier one had (args on
		// completion, result on start); keep the union.
		prev := t.items[i].Tool
		if len(p.Args) == 0 {
			p.Args = prev.Args
		}
		if p.Result == "" {
			p.Result = prev.Result
		}
		if p.Error == "" {
			p.Error = prev.Error
		}
		t.items[i].Tool = p
		t.items[i].rev++
		t.invalidate(i)
		return
	}
	t.push(Item{Kind: ItemTool, ID: p.ToolCallID, Tool: p})
	t.toolIndex[p.ToolCallID] = len(t.items) - 1
}

func (t *Transcript) addApproval(p protocol.ApprovalRequestPayload) {
	t.closeLive()
	if i, ok := t.approvalIndex[p.ApprovalID]; ok {
		t.items[i].Approval = p
		t.items[i].rev++
		t.invalidate(i)
		return
	}
	t.push(Item{Kind: ItemApproval, ID: p.ApprovalID, Approval: p})
	t.approvalIndex[p.ApprovalID] = len(t.items) - 1
}

// closeLive ends the current streaming item and forces one final render: the
// live assistant item renders as plain text, so it must be re-rendered as
// markdown once it is no longer live.
func (t *Transcript) closeLive() {
	if t.live < 0 || t.live >= len(t.items) {
		t.live = -1
		return
	}
	t.items[t.live].rev++
	t.invalidate(t.live)
	t.live = -1
}

func (t *Transcript) push(it Item) {
	it.At = time.Now()
	it.rev = 1
	t.items = append(t.items, it)
	t.invalidate(len(t.items) - 1)
}

func (t *Transcript) invalidate(i int) {
	t.dirty = true
	if i >= 0 && i < len(t.renderedRev) {
		t.renderedRev[i] = 0
	}
}

// --- scrolling -----------------------------------------------------------

// ScrollUp detaches from the tail: the user has taken control of the viewport.
func (t *Transcript) ScrollUp(n int) {
	t.follow = false
	t.vp.ScrollUp(n)
}

// ScrollDown re-attaches to the tail once the bottom is reached.
func (t *Transcript) ScrollDown(n int) {
	t.vp.ScrollDown(n)
	if t.vp.AtBottom() {
		t.follow = true
	}
}

// PageUp scrolls one viewport height up and detaches from the tail.
func (t *Transcript) PageUp() {
	t.follow = false
	t.vp.PageUp()
}

// PageDown scrolls one viewport height down and re-attaches at the bottom.
func (t *Transcript) PageDown() {
	t.vp.PageDown()
	if t.vp.AtBottom() {
		t.follow = true
	}
}

// ScrollToTail jumps to the newest content and resumes following.
func (t *Transcript) ScrollToTail() {
	t.follow = true
	t.vp.GotoBottom()
}

// Following reports whether new content scrolls into view automatically.
func (t *Transcript) Following() bool { return t.follow }

// Content returns the rendered transcript (plain or styled, per theme).
func (t *Transcript) Content() string {
	t.render(true)
	return t.vp.GetContent()
}

// View renders the visible window. While throttled, a dirty transcript keeps
// the last frame until Flush: streaming deltas arrive faster than a terminal
// can usefully redraw.
func (t *Transcript) View() string {
	if t.throttled && t.dirty {
		return t.vp.View()
	}
	t.render(false)
	return t.vp.View()
}

func (t *Transcript) render(force bool) {
	if !force && t.throttled && t.dirty {
		return
	}
	if !t.dirty && t.renderedWidth == t.width {
		return
	}
	if t.renderedWidth != t.width || len(t.rendered) != len(t.items) {
		t.rendered = make([]string, len(t.items))
		t.renderedRev = make([]int, len(t.items))
		t.renderedWidth = t.width
	}

	var b strings.Builder
	for i := range t.items {
		if t.renderedRev[i] != t.items[i].rev {
			t.rendered[i] = t.renderItem(i, &t.items[i])
			t.renderedRev[i] = t.items[i].rev
		}
		if i > 0 {
			b.WriteString(separator(t.items[i-1].Kind, t.items[i].Kind))
		}
		b.WriteString(t.rendered[i])
	}

	t.vp.SetContent(b.String())
	if t.follow {
		t.vp.GotoBottom()
	}
	t.dirty = false
}

// separator controls vertical rhythm: blank lines around prose, tight lines
// inside a turn's tool activity.
func separator(prev, cur ItemKind) string {
	switch cur {
	case ItemUser, ItemAssistant, ItemNotice, ItemError, ItemApproval:
		return "\n\n"
	case ItemTool, ItemThought:
		if prev == ItemAssistant || prev == ItemTool || prev == ItemThought {
			return "\n"
		}
		return "\n\n"
	default:
		return "\n"
	}
}

// --- item rendering ------------------------------------------------------

func (t *Transcript) renderItem(i int, it *Item) string {
	w := max(t.width, 20)

	switch it.Kind {
	case ItemUser:
		return t.theme.User.Render(t.theme.Symbols.User + " " + it.Text)

	case ItemAssistant:
		// The live item is re-parsed on every delta; render it as plain text
		// and let closeLive re-render it as markdown. Re-parsing partial
		// markdown is quadratic over a turn.
		if i == t.live {
			return t.theme.Assistant.Render(it.Text)
		}
		return t.md.Render(it.Text)

	case ItemThought:
		return t.theme.Thought.Render(indent(it.Text, t.theme.Symbols.Thought+" "))

	case ItemTool:
		return t.renderTool(it, w)

	case ItemApproval:
		return t.renderApproval(it, w)

	case ItemError:
		return t.theme.Error.Render(t.theme.Symbols.Error + " " + it.Text)

	case ItemNotice:
		return t.theme.Notice.Render(t.theme.Symbols.Notice + " " + it.Text)

	default:
		return it.Text
	}
}

func (t *Transcript) renderTool(it *Item, width int) string {
	p := it.Tool
	sym, statusStyle, label := t.theme.Symbols.Tool, t.theme.ToolRunning, "running"
	switch p.Status {
	case protocol.ToolCallStarted:
		label = "started"
	case protocol.ToolCallRunning:
		label = "running"
	case protocol.ToolCallCompleted:
		sym, statusStyle, label = t.theme.Symbols.ToolDone, t.theme.ToolDone, "done"
	case protocol.ToolCallFailed:
		sym, statusStyle, label = t.theme.Symbols.ToolFail, t.theme.ToolFailed, "failed"
	}

	head := statusStyle.Render(sym) + " " + t.theme.ToolName.Render(p.Name)
	if label != "" {
		head += " " + statusStyle.Render("· "+label)
	}

	var b strings.Builder
	b.WriteString(head)
	if args := prettyJSON(p.Args); args != "" {
		b.WriteString("\n")
		b.WriteString(t.theme.ToolArgs.Render(indentAll(args, "  ")))
	}
	if p.Result != "" {
		b.WriteString("\n")
		b.WriteString(t.theme.ToolArgs.Render(indentAll(p.Result, "  ")))
	}
	if p.Error != "" {
		b.WriteString("\n")
		b.WriteString(t.theme.ToolFailed.Render(indentAll(p.Error, "  ")))
	}
	return lipgloss.NewStyle().MaxWidth(width).Render(b.String())
}

func (t *Transcript) renderApproval(it *Item, width int) string {
	p := it.Approval
	boxWidth := min(max(width-2, 20), 84)

	var b strings.Builder
	b.WriteString(t.theme.ApprovalTitle.Render("approval · " + string(p.Kind)))
	if p.Title != "" {
		b.WriteString("\n")
		b.WriteString(t.theme.ApprovalBody.Render(p.Title))
	}
	if detail := prettyJSON(p.Detail); detail != "" {
		b.WriteString("\n")
		b.WriteString(t.theme.ApprovalBody.Render(detail))
	}
	b.WriteString("\n")

	if it.Resolved {
		b.WriteString(t.theme.ApprovalDone.Render(t.theme.Symbols.ToolDone + " " + string(it.Decision)))
	} else {
		// The action row lives in the approval panel, which owns selection
		// state; the transcript only records the request.
		b.WriteString(t.theme.ApprovalDone.Render("pending"))
	}

	return t.theme.ApprovalFrame.Width(boxWidth).Render(b.String())
}

// --- helpers -------------------------------------------------------------

func systemInitText(p protocol.SystemInitPayload) string {
	parts := make([]string, 0, 3)
	if p.Harness != "" {
		v := p.Harness
		if p.HarnessVersion != "" {
			v += " " + p.HarnessVersion
		}
		parts = append(parts, v)
	}
	if p.Model != "" {
		parts = append(parts, p.Model)
	}
	if len(p.Capabilities) > 0 {
		parts = append(parts, fmt.Sprintf("%d capabilities", len(p.Capabilities)))
	}
	if len(parts) == 0 {
		return "session started"
	}
	return strings.Join(parts, " · ")
}

func blocksText(blocks []protocol.Block) string {
	lines := make([]string, 0, len(blocks))
	for _, blk := range blocks {
		switch blk.Type {
		case protocol.BlockText:
			lines = append(lines, blk.Text)
		case protocol.BlockImage:
			line := "[image]"
			if blk.Path != "" {
				line += " " + blk.Path
			}
			lines = append(lines, line)
		case protocol.BlockFileRef:
			lines = append(lines, "[file] "+blk.Path)
		}
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

// indent prefixes the first line and aligns continuation lines under it.
func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n"+strings.Repeat(" ", lipgloss.Width(prefix)))
}

// indentAll prefixes every line.
func indentAll(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n")
}

// AddNotice appends a host-authored notice (connection state, hints).
func (t *Transcript) AddNotice(text string) {
	t.push(Item{Kind: ItemNotice, Text: text})
}

// AddError appends a host-authored error line.
func (t *Transcript) AddError(text string) {
	t.push(Item{Kind: ItemError, Text: text})
}
