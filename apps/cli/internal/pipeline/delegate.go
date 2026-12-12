package pipeline

// Delegation: registering an ACP agent as a tool of our own agent.
//
// This is where the two ACP roles meet (ADR-0011). Our harness gets a
// `delegate_task` tool; calling it spawns an external ACP agent whose file and
// terminal calls are served by our confined ports, and whose work is appended to
// our event log under a child session id. The result is a hand we did not have,
// plus an audit trail of what that hand did.

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/gateway/acp"
	"github.com/lipstick-dev/lipstick/gateway/acp/local"
	"github.com/lipstick-dev/lipstick/storage"
)

// delegateConfig is what the tool plane needs to expose delegation.
type delegateConfig struct {
	// Command is the external agent's argv.
	Command []string
	// Events receives the delegated agent's canonical events.
	Events storage.EventLog
	// ParentSession scopes the child session ids ("<parent>#delegate-1").
	ParentSession string
	// Workspace is the shared world: the external agent is confined to it and
	// our agent already works there, so a delegated edit is visible to both.
	Workspace string
}

// registerDelegate adds the delegation tool to a registry.
//
// The tool is only present when an agent command is configured: advertising it
// unconditionally would make our agent plan around a capability that answers
// with an error.
func registerDelegate(reg *capability.Registry, cfg delegateConfig) error {
	if reg == nil || len(cfg.Command) == 0 {
		return nil
	}
	fs, err := local.NewFS(cfg.Workspace)
	if err != nil {
		return err
	}
	terms, err := local.NewTerminals(cfg.Workspace, nil)
	if err != nil {
		return err
	}

	var (
		mu   sync.Mutex
		next int
	)

	return reg.Register(capability.Tool{
		Name: "delegate_task",
		Description: "Hand a self-contained subtask to an external coding agent and return its answer. " +
			"The agent works in the same workspace, and everything it does is recorded.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"task": {"type": "string", "description": "what the external agent should do"}
			},
			"required": ["task"]
		}`),
		Source: capability.SourceAgent,
	}, func(ctx context.Context, args json.RawMessage) (*capability.Result, error) {
		var in struct {
			Task string `json:"task"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, fmt.Errorf("delegate_task: %w", err)
		}
		if in.Task == "" {
			return nil, fmt.Errorf("delegate_task: task is required")
		}

		mu.Lock()
		next++
		childID := delegateChildID(cfg.ParentSession, next)
		mu.Unlock()

		d := &acp.Delegate{
			Command:   cfg.Command,
			Cwd:       cfg.Workspace,
			Files:     fs,
			Terminals: terms,
			Events:    cfg.Events,
			// No approver: a delegated agent's permission requests are
			// canceled rather than approved by proxy. A human decision
			// for a subtask we did not surface is not a decision.
			Permission: nil,
			Info:       acp.Implementation{Name: "lipstick", Version: "delegate"},
		}
		res, err := d.Run(ctx, childID, in.Task)
		if err != nil {
			return capability.Errorf("delegation failed: %v", err), nil
		}
		return capability.Text(res.Text), nil
	})
}

// delegateChildID is exported for tests that need the naming rule.
func delegateChildID(parent string, n int) string {
	return fmt.Sprintf("%s#delegate-%d", parent, n)
}
