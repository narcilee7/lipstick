package transcript

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/components/theme"
	"github.com/lipstick-dev/lipstick/protocol"
)

func textDelta(s string) protocol.Event {
	return protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: s}}
}

func thoughtDelta(s string) protocol.Event {
	return protocol.Event{Type: protocol.EventThoughtDelta, Payload: protocol.TextDeltaPayload{Delta: s}}
}

func toolEvent(p protocol.ToolCallPayload) protocol.Event {
	return protocol.Event{Type: protocol.EventToolCall, Payload: p}
}

func TestTextDeltasCoalesce(t *testing.T) {
	tr := New(theme.Plain(), 60, 20)

	for _, s := range []string{"Hello", ", ", "world"} {
		if !tr.Apply(textDelta(s)) {
			t.Fatalf("delta %q reported no change", s)
		}
	}
	items := tr.Items()
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1 (deltas must coalesce)", len(items))
	}
	if items[0].Kind != ItemAssistant || items[0].Text != "Hello, world" {
		t.Fatalf("item = %+v", items[0])
	}
}

func TestThoughtAndTextStaySeparate(t *testing.T) {
	tr := New(theme.Plain(), 60, 20)
	tr.Apply(thoughtDelta("plan"))
	tr.Apply(textDelta("answer"))

	items := tr.Items()
	if len(items) != 2 {
		t.Fatalf("items = %d, want 2", len(items))
	}
	if items[0].Kind != ItemThought || items[1].Kind != ItemAssistant {
		t.Fatalf("kinds = %v, %v", items[0].Kind, items[1].Kind)
	}
}

func TestToolCallUpsertsByID(t *testing.T) {
	tr := New(theme.Plain(), 60, 20)
	tr.Apply(toolEvent(protocol.ToolCallPayload{
		ToolCallID: "tc1", Name: "read_file", Args: json.RawMessage(`{"path":"a"}`),
		Status: protocol.ToolCallStarted,
	}))
	tr.Apply(toolEvent(protocol.ToolCallPayload{
		ToolCallID: "tc1", Name: "read_file", Status: protocol.ToolCallCompleted, Result: "ok",
	}))

	items := tr.Items()
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1 (tool calls upsert by id)", len(items))
	}
	got := items[0].Tool
	if got.Status != protocol.ToolCallCompleted || got.Result != "ok" {
		t.Fatalf("tool = %+v", got)
	}
	if string(got.Args) != `{"path":"a"}` {
		t.Fatalf("args lost on completion: %s", got.Args)
	}
}

func TestApprovalLifecycle(t *testing.T) {
	tr := New(theme.Plain(), 60, 20)
	tr.Apply(protocol.Event{
		Type:    protocol.EventApprovalRequest,
		Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap-1", Kind: protocol.ApprovalCommandExecution, Title: "rm -rf dist"},
	})

	req, ok := tr.PendingApproval()
	if !ok || req.ApprovalID != "ap-1" {
		t.Fatalf("pending = %+v, %v", req, ok)
	}

	tr.Apply(protocol.Event{
		Type:    protocol.EventApprovalResolved,
		Payload: protocol.ApprovalResolvedPayload{ApprovalID: "ap-1", Decision: protocol.DecisionDeny},
	})

	if _, ok := tr.PendingApproval(); ok {
		t.Fatal("approval still pending after resolution")
	}
	if it := tr.Items()[0]; !it.Resolved || it.Decision != protocol.DecisionDeny {
		t.Fatalf("item = %+v", it)
	}
}

// A replayed event carries only Raw JSON; a live event carries a typed payload.
// Both must fold into the same item.
func TestReplayedPayloadRendersLikeLive(t *testing.T) {
	raw, err := protocol.MarshalPayload(protocol.TextDeltaPayload{Delta: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	replayed := New(theme.Plain(), 60, 20)
	replayed.Apply(protocol.Event{Type: protocol.EventTextDelta, Raw: raw})

	live := New(theme.Plain(), 60, 20)
	live.Apply(textDelta("hi"))

	if got, want := replayed.Items()[0].Text, live.Items()[0].Text; got != want {
		t.Fatalf("replayed = %q, live = %q", got, want)
	}
}

func TestViewFollowsTailAndDetaches(t *testing.T) {
	tr := New(theme.Plain(), 40, 4)
	for i := 0; i < 20; i++ {
		tr.AddNotice(strings.Repeat("x", 30))
	}
	if !tr.Following() {
		t.Fatal("expected to follow the tail")
	}
	tr.ScrollUp(2)
	if tr.Following() {
		t.Fatal("scrolling up must detach from the tail")
	}
	tr.ScrollToTail()
	if !tr.Following() {
		t.Fatal("ScrollToTail must resume following")
	}
}

func TestStreamingUpdatesAreVisible(t *testing.T) {
	tr := New(theme.Plain(), 40, 10)
	tr.Apply(textDelta("alpha"))
	if !strings.Contains(tr.View(), "alpha") {
		t.Fatalf("first delta not rendered:\n%s", tr.View())
	}
	tr.Apply(textDelta(" beta"))
	if !strings.Contains(tr.View(), "alpha beta") {
		t.Fatalf("second delta not coalesced into the view:\n%s", tr.View())
	}
}

func TestPlainThemeHasNoEscapes(t *testing.T) {
	tr := New(theme.Plain(), 60, 20)
	tr.AddUser([]protocol.Block{{Type: protocol.BlockText, Text: "hi"}})
	tr.Apply(textDelta("**bold** text"))
	tr.Apply(toolEvent(protocol.ToolCallPayload{ToolCallID: "t", Name: "run", Status: protocol.ToolCallFailed, Error: "boom"}))

	if out := tr.Content(); strings.Contains(out, "\x1b[") {
		t.Fatalf("plain theme emitted ANSI: %q", out)
	}
}

func TestResizeInvalidatesRenderCache(t *testing.T) {
	tr := New(theme.Plain(), 80, 20)
	tr.Apply(textDelta(strings.Repeat("word ", 30)))
	wide := tr.View()

	tr.SetSize(30, 20)
	narrow := tr.View()
	if wide == narrow {
		t.Fatal("view did not rewrap after resize")
	}
	if !strings.Contains(strings.ReplaceAll(narrow, "\n", " "), "word") {
		t.Fatalf("narrow view lost content: %q", narrow)
	}
}

func TestUsageAndProgress(t *testing.T) {
	tr := New(theme.Plain(), 60, 20)
	tr.Apply(protocol.Event{Type: protocol.EventUsage, Payload: protocol.UsagePayload{InputTokens: 12, OutputTokens: 3}})
	tr.Apply(protocol.Event{Type: protocol.EventProgress, Payload: protocol.ProgressPayload{Message: "working"}})

	if tr.LastUsage.InputTokens != 12 {
		t.Fatalf("usage = %+v", tr.LastUsage)
	}
	if tr.Progress != "working" {
		t.Fatalf("progress = %q", tr.Progress)
	}
}

func TestTurnCompletedStopsRunning(t *testing.T) {
	tr := New(theme.Plain(), 60, 20)
	tr.Running = true
	tr.Apply(protocol.Event{Type: protocol.EventTurnCompleted, Payload: protocol.TurnCompletedPayload{StopReason: "end_turn"}})

	if tr.Running {
		t.Fatal("still running after turn_completed")
	}
	if last := tr.Items()[len(tr.Items())-1]; last.Kind != ItemNotice || !strings.Contains(last.Text, "end_turn") {
		t.Fatalf("last item = %+v", last)
	}
}

func TestRenderAllItemKinds(t *testing.T) {
	tr := New(theme.Plain(), 50, 60)
	tr.AddUser([]protocol.Block{
		{Type: protocol.BlockText, Text: "look"},
		{Type: protocol.BlockImage, Path: "/tmp/a.png"},
		{Type: protocol.BlockFileRef, Path: "notes.md"},
	})
	tr.Apply(textDelta("assistant says hi"))
	tr.Apply(thoughtDelta("thinking"))
	tr.Apply(toolEvent(protocol.ToolCallPayload{
		ToolCallID: "t1", Name: "run", Args: json.RawMessage(`{"cmd":"ls"} `),
		Status: protocol.ToolCallFailed, Error: "exit 1",
	}))
	tr.Apply(protocol.Event{Type: protocol.EventError, Payload: protocol.ErrorPayload{Message: "boom"}})
	tr.Apply(protocol.Event{Type: protocol.EventSystemInit, Payload: protocol.SystemInitPayload{
		Harness: "pi", HarnessVersion: "1.0", Model: "m", Capabilities: map[string]bool{"a": true},
	}})
	tr.Apply(protocol.Event{Type: protocol.EventSessionState, Payload: protocol.SessionStatePayload{Kind: protocol.SessionRebound, Detail: "child"}})

	out := tr.Content()
	for _, want := range []string{"look", "[image] /tmp/a.png", "[file] notes.md", "assistant says hi", "thinking", "run", "failed", "exit 1", "boom", "pi 1.0", "m", "1 capabilities", "session rebound: child"} {
		if !strings.Contains(out, want) {
			t.Fatalf("content missing %q:\n%s", want, out)
		}
	}
}

func TestResolveApprovalDirect(t *testing.T) {
	tr := New(theme.Plain(), 50, 20)
	if tr.ResolveApproval("missing", protocol.DecisionDeny) {
		t.Fatal("resolved an unknown approval")
	}
	tr.Apply(protocol.Event{Type: protocol.EventApprovalRequest, Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap-2", Title: "x"}})
	if !tr.ResolveApproval("ap-2", protocol.DecisionAllowOnce) {
		t.Fatal("resolution reported no change")
	}
	if tr.ResolveApproval("ap-2", protocol.DecisionAllowOnce) {
		t.Fatal("identical resolution reported a change")
	}
	if !strings.Contains(tr.Content(), "allow_once") {
		t.Fatalf("resolved approval not rendered:\n%s", tr.Content())
	}
}

func TestScrollPages(t *testing.T) {
	tr := New(theme.Plain(), 30, 4)
	for i := 0; i < 10; i++ {
		tr.AddNotice("line")
	}
	tr.PageUp()
	if tr.Following() {
		t.Fatal("page up must detach")
	}
	tr.PageDown()
	for i := 0; i < 20; i++ {
		tr.PageDown()
	}
	if !tr.Following() {
		t.Fatal("paging to the bottom must resume following")
	}
	tr.ScrollUp(1)
	tr.ScrollDown(1000)
	if !tr.Following() {
		t.Fatal("scrolling down to the bottom must resume following")
	}
}
