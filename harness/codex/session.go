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
			Capabilities: map[string]bool{
				"streaming":      true,
				"session_resume": true,
				"steering":       true,
				"approval":       true,
			},
		},
	})

	if err := s.rt.conn.Call(ctx, "turn/start", map[string]any{
		"threadId": s.threadID,
		"input": []map[string]any{{
			"type": "text",
			"text": harness.PromptText(input),
		}},
	}, &res); err != nil {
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

func (s *session) Close(ctx context.Context) error { return nil }

var _ harness.BoundSession = (*session)(nil)
var _ harness.Steerable = (*session)(nil)
var _ harness.Interruptible = (*session)(nil)
