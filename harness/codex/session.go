package codex

import (
	"context"
	"encoding/json"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/runwatch"
	"github.com/lipstick-dev/lipstick/protocol"
)

type session struct {
	rt       *runtime
	threadID string
	// sandbox is the translated harness-native policy for this thread's
	// turns. Nil means "leave Codex's own default alone".
	sandbox map[string]any
}

func (s *session) Ref() harness.SessionRef {
	return harness.SessionRef{Driver: "codex", Value: s.threadID}
}

func (s *session) Run(ctx context.Context, input protocol.Input) (harness.RunHandle, error) {
	var res json.RawMessage
	// Codex 0.167 (v2 schema) takes a typed input array; the older
	// "userInput" string no longer validates.
	// Subscribe before the turn starts: events published while nobody is
	// listening are gone, and the run must open with a system_init snapshot.
	h := runwatch.Start(s.rt.bus, s.rt.exited)
	s.rt.bus.Publish(protocol.Event{
		Type: protocol.EventSystemInit,
		Payload: &protocol.SystemInitPayload{
			Harness:        "codex",
			HarnessVersion: s.rt.version,
			Model:          s.rt.model,
			Capabilities:   s.rt.caps.Map(),
		},
	})

	params := map[string]any{
		"threadId": s.threadID,
		"input": []map[string]any{{
			"type": "text",
			"text": harness.PromptText(input),
		}},
	}
	if s.sandbox != nil {
		// SandboxPolicy override for this turn and subsequent ones; the shape
		// is Codex app-server's tagged enum, not lipstick's policy.
		params["sandboxPolicy"] = s.sandbox
	}
	if err := s.rt.conn.Call(ctx, "turn/start", params, &res); err != nil {
		h.Finish(harness.RunResult{}, err)
		return nil, err
	}
	return h, nil
}

func (s *session) Steer(ctx context.Context, input protocol.Input) error {
	var res json.RawMessage
	return s.rt.conn.Call(ctx, "turn/steer", map[string]any{
		"threadId": s.threadID,
		"turnId":   s.rt.currentTurnID(),
		"input":    harness.PromptText(input),
	}, &res)
}

func (s *session) Interrupt(ctx context.Context) error {
	var res json.RawMessage
	return s.rt.conn.Call(ctx, "turn/interrupt", map[string]any{
		"threadId": s.threadID,
		"turnId":   s.rt.currentTurnID(),
	}, &res)
}

// SetSandbox implements harness.SandboxConfigurable: the policy applies to
// this thread's next turn.
func (s *session) SetSandbox(policy map[string]any) error {
	s.sandbox = policy
	return nil
}

func (s *session) Close(ctx context.Context) error { return nil }

var _ harness.BoundSession = (*session)(nil)
var _ harness.Steerable = (*session)(nil)
var _ harness.Interruptible = (*session)(nil)
