package acp

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
)

// fakeAgent is an external ACP agent. It answers the client's calls and, in
// return, exercises every reverse call a real agent makes: it reads a file, runs
// a command, asks for permission, and streams an update.
type fakeAgent struct {
	mu       sync.Mutex
	readBack string
	writeErr error
	termOut  string
	exitCode int
	permResp PermissionResponse
}

func (a *fakeAgent) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	switch req.Method {
	case MethodInitialize:
		_ = conn.Reply(ctx, req.ID, InitializeResponse{
			ProtocolVersion: ProtocolVersion,
			AgentInfo:       Implementation{Name: "fake-agent", Version: "1"},
		})
	case MethodSessionNew:
		_ = conn.Reply(ctx, req.ID, NewSessionResponse{SessionID: "ext-1"})
	case MethodSessionPrompt:
		// The reverse calls must run off the handler: jsonrpc2 does not read
		// responses while a handler is running, so a nested conn.Call inside
		// Handle deadlocks the connection.
		go a.runTurn(ctx, conn, req.ID)
	default:
		if !req.Notif {
			_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound})
		}
	}
}

func (a *fakeAgent) runTurn(ctx context.Context, conn *jsonrpc2.Conn, id jsonrpc2.ID) {
	{
		// Reverse calls, in the order a real agent performs them.
		var read struct {
			Content string `json:"content"`
		}
		if err := conn.Call(ctx, "fs/read_text_file", ReadFileRequest{
			SessionID: "ext-1", Path: "/work/a.txt",
		}, &read); err == nil {
			a.mu.Lock()
			a.readBack = read.Content
			a.mu.Unlock()
		}

		// A write outside the roots must come back as an error, not a success.
		var ignored any
		a.mu.Lock()
		a.writeErr = conn.Call(ctx, "fs/write_text_file", WriteFileRequest{
			SessionID: "ext-1", Path: "/etc/passwd", Content: "x",
		}, &ignored)
		a.mu.Unlock()

		var created struct {
			TerminalID string `json:"terminalId"`
		}
		if err := conn.Call(ctx, "terminal/create", TerminalCreateRequest{
			SessionID: "ext-1", Command: "echo", Args: []string{"from-agent"},
		}, &created); err == nil {
			var exit TerminalExit
			_ = conn.Call(ctx, "terminal/wait_for_exit", map[string]any{
				"sessionId": "ext-1", "terminalId": created.TerminalID,
			}, &exit)
			var out TerminalOutput
			_ = conn.Call(ctx, "terminal/output", map[string]any{
				"sessionId": "ext-1", "terminalId": created.TerminalID,
			}, &out)
			a.mu.Lock()
			a.termOut = out.Output
			if exit.ExitCode != nil {
				a.exitCode = *exit.ExitCode
			}
			a.mu.Unlock()
			_ = conn.Call(ctx, "terminal/release", map[string]any{
				"sessionId": "ext-1", "terminalId": created.TerminalID,
			}, &ignored)
		}

		var perm PermissionResponse
		if err := conn.Call(ctx, MethodRequestPermission, PermissionRequest{
			SessionID: "ext-1",
			Options:   StandardPermissionOptions(),
		}, &perm); err == nil {
			a.mu.Lock()
			a.permResp = perm
			a.mu.Unlock()
		}

		// Stream one update, then finish the turn.
		_ = conn.Notify(ctx, MethodSessionUpdate, SessionUpdateEnvelope{
			SessionID: "ext-1",
			Update:    TextChunk("hello from agent"),
		})
		_ = conn.Reply(ctx, id, PromptResponse{StopReason: StopEndTurn})
	}
}

// fsStub is a confined filesystem: reads inside the root work, anything else is
// refused the way acp/local refuses it.
type fsStub struct{ reads, writes int }

func (f *fsStub) ReadTextFile(_ context.Context, req ReadFileRequest) (string, error) {
	f.reads++
	if req.Path != "/work/a.txt" {
		return "", errOutside
	}
	return "file contents", nil
}

func (f *fsStub) WriteTextFile(_ context.Context, req WriteFileRequest) error {
	f.writes++
	return errOutside // every write in this test is out of bounds
}

type errString string

func (e errString) Error() string { return string(e) }

const errOutside = errString("acp/local: path is outside the allowed roots")

// termStub stands in for the sandboxed terminal service.
type termStub struct{ created, released int }

func (t *termStub) Create(context.Context, TerminalCreateRequest) (string, error) {
	t.created++
	return "term-1", nil
}
func (t *termStub) Output(context.Context, string, string) (TerminalOutput, error) {
	return TerminalOutput{Output: "from-agent\n", ExitStatus: &TerminalExit{ExitCode: intPtr(0)}}, nil
}
func (t *termStub) WaitForExit(context.Context, string, string) (TerminalExit, error) {
	return TerminalExit{ExitCode: intPtr(0)}, nil
}
func (t *termStub) Kill(context.Context, string, string) error { return nil }
func (t *termStub) Release(context.Context, string, string) error {
	t.released++
	return nil
}

func intPtr(i int) *int { return &i }

func dialFake(t *testing.T) (*Client, *fakeAgent, *fsStub, *termStub) {
	t.Helper()
	clientSide, agentSide := net.Pipe()
	agent := &fakeAgent{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() {
		_ = jsonrpc2.NewConn(ctx, jsonrpc2.NewPlainObjectStream(agentSide), agent)
		<-ctx.Done()
	}()

	fs := &fsStub{}
	terms := &termStub{}
	client, err := Dial(ctx, clientSide, clientSide, Implementation{Name: "lipstick"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	client.Files = fs
	client.Terminals = terms
	client.Permission = PermissionApproverFunc(func(context.Context, PermissionRequest) PermissionResponse {
		return PermissionResponse{Outcome: PermissionOutcome{Outcome: PermissionOutcomeSelect, OptionID: PermissionAllowOnce}}
	})
	return client, agent, fs, terms
}

func TestClientServesAgentReverseCalls(t *testing.T) {
	client, agent, fs, terms := dialFake(t)

	updates := make(chan SessionUpdateEnvelope, 4)
	client.OnUpdate = func(env SessionUpdateEnvelope) { updates <- env }

	sid, err := client.NewSession(context.Background(), NewSessionRequest{Cwd: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	if sid != "ext-1" {
		t.Fatalf("session id = %q", sid)
	}

	stop, err := client.Prompt(context.Background(), sid, TextPrompt("do it"))
	if err != nil {
		t.Fatal(err)
	}
	if stop != StopEndTurn {
		t.Fatalf("stop = %q", stop)
	}

	agent.mu.Lock()
	readBack, writeErr, termOut, exitCode, perm := agent.readBack, agent.writeErr, agent.termOut, agent.exitCode, agent.permResp
	agent.mu.Unlock()

	if readBack != "file contents" {
		t.Fatalf("agent read %q", readBack)
	}
	// The out-of-bounds write must have surfaced as an error to the agent.
	if writeErr == nil {
		t.Fatal("out-of-bounds write reported success to the agent")
	}
	if termOut == "" || exitCode != 0 {
		t.Fatalf("terminal output = %q exit=%d", termOut, exitCode)
	}
	if perm.Outcome.OptionID != PermissionAllowOnce {
		t.Fatalf("permission = %+v", perm)
	}
	if fs.reads != 1 || fs.writes != 1 {
		t.Fatalf("fs calls = %d/%d", fs.reads, fs.writes)
	}
	if terms.created != 1 || terms.released != 1 {
		t.Fatalf("terminal calls = created %d released %d", terms.created, terms.released)
	}

	select {
	case env := <-updates:
		update, _ := env.Update.(map[string]any)
		if update["sessionUpdate"] != "agent_message_chunk" {
			t.Fatalf("update = %+v", update)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no session/update reached the sink")
	}
}

// Without an approver the client cancels. Silence must never become consent.
func TestClientRejectsWithoutApprover(t *testing.T) {
	client, agent, _, _ := dialFake(t)
	client.Permission = nil

	if _, err := client.NewSession(context.Background(), NewSessionRequest{Cwd: "/work"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Prompt(context.Background(), "ext-1", TextPrompt("x")); err != nil {
		t.Fatal(err)
	}
	agent.mu.Lock()
	perm := agent.permResp
	agent.mu.Unlock()
	if perm.Outcome.Outcome != PermissionOutcomeCancel {
		t.Fatalf("permission outcome = %+v, want cancel", perm.Outcome)
	}
}

// An agent whose protocol version differs must not be spoken to at all.
func TestDialRefusesVersionMismatch(t *testing.T) {
	clientSide, agentSide := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		conn := jsonrpc2.NewConn(ctx, jsonrpc2.NewPlainObjectStream(agentSide), jsonrpc2.HandlerWithError(
			func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
				return InitializeResponse{ProtocolVersion: ProtocolVersion + 1}, nil
			}))
		<-ctx.Done()
		_ = conn.Close()
	}()

	if _, err := Dial(ctx, clientSide, clientSide, Implementation{Name: "lipstick"}); err == nil {
		t.Fatal("mismatched protocol accepted")
	}
}
