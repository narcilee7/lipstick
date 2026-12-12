package acp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage/mem"
)

// fakeAgentScript is a tiny ACP agent used to test delegation offline. It streams
// two chunks, reports a tool call, and stops.
const fakeAgentScript = `#!/bin/sh
exec 3<&0
while IFS= read -r line <&3; do
  case "$line" in
    *'"method":"initialize"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{},"authMethods":[],"agentInfo":{"name":"script-agent"}}}\n' "$id"
      ;;
    *'"method":"session/new"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ext-1"}}\n' "$id"
      ;;
    *'"method":"session/prompt"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ext-1","update":{"sessionUpdate":"tool_call","toolCallId":"tc1","title":"read_file","status":"pending"}}}\n'
      printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ext-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"delegated answer"}}}}\n'
      printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ext-1","update":{"sessionUpdate":"tool_call_update","toolCallId":"tc1","status":"completed"}}}\n'
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id"
      ;;
  esac
done
`

func TestDelegateRecordsEventsAndReturnsText(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "agent.sh")
	if err := os.WriteFile(script, []byte(fakeAgentScript), 0o755); err != nil {
		t.Fatal(err)
	}

	log := mem.NewEventLog()
	d := &Delegate{
		Command: []string{"sh", script},
		Cwd:     dir,
		Events:  log,
	}

	res, err := d.Run(context.Background(), "child-s1", "do the subtask")
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "delegated answer" {
		t.Fatalf("text = %q", res.Text)
	}
	if res.StopReason != StopEndTurn {
		t.Fatalf("stop = %q", res.StopReason)
	}

	// The agent's work is now our durable history.
	events, err := log.Read(context.Background(), "child-s1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var types []protocol.EventType
	for _, ev := range events {
		types = append(types, ev.Type)
	}
	// Deltas are ephemeral by design; the durable record is the assembled
	// message plus the tool call lifecycle.
	want := []protocol.EventType{protocol.EventToolCall, protocol.EventToolCall, protocol.EventAgentMessage}
	if len(types) != len(want) {
		t.Fatalf("recorded %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("recorded %v, want %v", types, want)
		}
	}
	msg, ok := events[2].Payload.(*protocol.AgentMessagePayload)
	if !ok || msg.Text != "delegated answer" {
		t.Fatalf("durable message = %#v", events[2].Payload)
	}
	// Upsert semantics: the two tool_call records share an id.
	first := events[0].Payload.(*protocol.ToolCallPayload)
	last := events[1].Payload.(*protocol.ToolCallPayload)
	if first.ToolCallID != last.ToolCallID || first.Status == last.Status {
		t.Fatalf("tool call did not evolve: %+v -> %+v", first, last)
	}
}

func TestDelegateRequiresCommandAndCwd(t *testing.T) {
	if _, err := (&Delegate{}).Run(context.Background(), "s", "x"); err == nil {
		t.Fatal("delegate without command accepted")
	}
	if _, err := (&Delegate{Command: []string{"sh"}}).Run(context.Background(), "s", "x"); err == nil {
		t.Fatal("delegate without cwd accepted")
	}
}

// Real agent, opt-in: this is the delegation path an operator would run.
func TestRealDelegate(t *testing.T) {
	spec := os.Getenv("LIPSTICK_ACP_AGENT")
	if spec == "" {
		t.Skip("set LIPSTICK_ACP_AGENT to a command that speaks ACP on stdio")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("delegated-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := mem.NewEventLog()
	d := &Delegate{
		Command: strings.Fields(spec),
		Cwd:     dir,
		Files:   dirFS{root: dir},
		Events:  log,
		Permission: PermissionApproverFunc(func(context.Context, PermissionRequest) PermissionResponse {
			return PermissionResponse{Outcome: PermissionOutcome{Outcome: PermissionOutcomeSelect, OptionID: PermissionAllowOnce}}
		}),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	res, err := d.Run(ctx, "child-real", "Read note.txt and reply with its exact contents.")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("stop=%s updates=%d text=%q", res.StopReason, res.Updates, res.Text)
	if !strings.Contains(res.Text, "delegated-secret") {
		t.Fatalf("agent did not read through our fs port: %q", res.Text)
	}
	events, err := log.Read(ctx, "child-real", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 {
		t.Fatal("delegated work left no events")
	}
}

func TestStreamEndsWithoutTurnCompletion(t *testing.T) {
	// An agent that closes its stream instead of answering must surface an
	// error, not an empty success.
	dir := t.TempDir()
	script := filepath.Join(dir, "agent.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Delegate{Command: []string{"sh", script}, Cwd: dir}).Run(context.Background(), "s", "x"); err == nil {
		t.Fatal("dead agent reported success")
	}
}

// dirFS is the minimal filesystem port used by the opt-in real-agent test.
// The confined implementation is tested in gateway/acp/local; importing it here
// would be a cycle (local imports acp).
type dirFS struct{ root string }

func (d dirFS) ReadTextFile(_ context.Context, req ReadFileRequest) (string, error) {
	data, err := os.ReadFile(req.Path)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (d dirFS) WriteTextFile(_ context.Context, req WriteFileRequest) error {
	return os.WriteFile(req.Path, []byte(req.Content), 0o644)
}
