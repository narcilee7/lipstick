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
	if err := s.rt.conn.Call(ctx, "turn/start", map[string]any{
		"threadId":  s.threadID,
		"userInput": flattenText(input),
	}, &res); err != nil {
		return nil, err
	}
	return runwatch.Start(s.rt.bus, s.rt.exited), nil
}

func (s *session) Steer(ctx context.Context, input protocol.Input) error {
	var res json.RawMessage
	return s.rt.conn.Call(ctx, "turn/steer", map[string]any{
		"threadId": s.threadID,
		"turnId":   s.rt.currentTurnID(),
		"input":    flattenText(input),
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

func flattenText(input protocol.Input) string {
	var text string
	for _, m := range input.Messages {
		for _, b := range m.Content {
			if b.Type == protocol.BlockText {
				text += b.Text
			}
		}
	}
	return text
}
