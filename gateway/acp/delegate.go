package acp

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage"
)

// Delegate runs one subtask on an external ACP agent and records everything that
// agent does as canonical events under a lipstick session id.
//
// This is the composition half of ADR-0037: our agent gets a hand it did not
// have, and the work is not a black box — it lands in the same event log as our
// own turns, so a delegated step is replayable and auditable.
type Delegate struct {
	// Command is the external agent's argv (it must speak ACP on stdio).
	Command []string
	// Cwd is the working directory offered to the session.
	Cwd string
	// Files and Terminals are the ports we serve to the agent; nil means the
	// capability is not offered, and the agent is told so.
	Files     FileSystem
	Terminals Terminals
	// Permission answers the agent's permission requests. Nil cancels them.
	Permission PermissionApprover
	// Events persists what the agent did. Nil keeps the events in memory only.
	Events storage.EventLog
	// Info identifies our client to the agent.
	Info Implementation
}

// Result is what a delegation produced.
type Result struct {
	// SessionID is the lipstick session id the agent's events were recorded
	// under.
	SessionID string
	// Text is the assembled assistant text.
	Text string
	// StopReason is the external agent's own stop reason.
	StopReason string
	// Updates counts converted updates; zero usually means the agent answered
	// without streaming.
	Updates int
}

// Run starts the agent, performs one turn, records the updates, and returns the
// answer.
func (d *Delegate) Run(ctx context.Context, sessionID, prompt string) (Result, error) {
	if len(d.Command) == 0 {
		return Result{}, fmt.Errorf("acp: delegate has no command")
	}
	if d.Cwd == "" {
		return Result{}, fmt.Errorf("acp: delegate has no working directory")
	}

	cmd := exec.CommandContext(ctx, d.Command[0], d.Command[1:]...)
	cmd.Dir = d.Cwd
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Result{}, err
	}
	stdout, serr := cmd.StdoutPipe()
	if serr != nil {
		return Result{}, serr
	}
	// Agent diagnostics go to the process's stderr, which we deliberately do
	// not consume into the protocol stream: ACP owns stdout.
	cmd.Stderr = nil
	if serr := cmd.Start(); serr != nil {
		return Result{}, serr
	}
	defer func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			// The agent may linger after the turn; do not leak it.
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	info := d.Info
	if info.Name == "" {
		info.Name = "lipstick-delegate"
	}
	client, err := Dial(ctx, stdout, stdin, info)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = client.Close() }()
	client.Files = d.Files
	client.Terminals = d.Terminals
	client.Permission = d.Permission

	var (
		mu      sync.Mutex
		text    strings.Builder
		updates int
	)
	client.OnUpdate = func(env SessionUpdateEnvelope) {
		update, ok := env.Update.(map[string]any)
		if !ok {
			return
		}
		if t, ok := TextFromUpdate(update); ok {
			mu.Lock()
			text.WriteString(t)
			mu.Unlock()
		}
		events := EventsFrom(sessionID, update)
		if len(events) == 0 {
			return
		}
		mu.Lock()
		updates += len(events)
		mu.Unlock()
		if d.Events == nil {
			return
		}
		for _, ev := range events {
			// One append per event: the log assigns the sequence, and a
			// failure must be visible in that order rather than as a gap.
			if _, aerr := d.Events.Append(ctx, sessionID, ev); aerr != nil {
				return
			}
		}
	}

	extSession, err := client.NewSession(ctx, NewSessionRequest{Cwd: d.Cwd})
	if err != nil {
		return Result{}, err
	}
	stop, err := client.Prompt(ctx, extSession, TextPrompt(prompt))
	if err != nil {
		return Result{}, err
	}

	mu.Lock()
	answer := text.String()
	mu.Unlock()

	// Streaming deltas are ephemeral: they reach live subscribers and are then
	// dropped. Durability comes from the assembled message, the same rule the
	// host follows for our own turns — otherwise a delegated step would leave
	// tool calls in the log but no record of what the agent concluded.
	if answer != "" && d.Events != nil {
		if _, err := d.Events.Append(ctx, sessionID, protocol.Event{
			SessionID: sessionID,
			Type:      protocol.EventAgentMessage,
			Payload:   &protocol.AgentMessagePayload{Text: answer},
		}); err != nil {
			return Result{}, err
		}
	}

	mu.Lock()
	defer mu.Unlock()
	return Result{SessionID: sessionID, Text: answer, StopReason: stop, Updates: updates}, nil
}
