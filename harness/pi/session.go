package pi

import (
	"context"
	"encoding/json"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/runwatch"
	"github.com/lipstick-dev/lipstick/protocol"
)

type session struct {
	rt *runtime
	id string
}

func (s *session) Ref() harness.SessionRef {
	return harness.SessionRef{Driver: "pi", Value: s.id}
}

func (s *session) Run(ctx context.Context, input protocol.Input) (harness.RunHandle, error) {
	resp, err := s.rt.command(ctx, map[string]any{
		"type":    "prompt",
		"message": flattenText(input),
	})
	if err != nil {
		return nil, err
	}
	if !resp.Success {
		return nil, piError(resp)
	}

	h := runwatch.Start(s.rt.bus, s.rt.exited)
	if disposition(resp.Data) == "handled" {
		// An extension consumed the prompt; no run was started.
		h.Finish(harness.RunResult{StopReason: "handled"}, nil)
	}
	return h, nil
}

func (s *session) Steer(ctx context.Context, input protocol.Input) error {
	return s.rt.notify(map[string]any{
		"type":    "steer",
		"message": flattenText(input),
	})
}

func (s *session) Interrupt(ctx context.Context) error {
	// Pi convention for interactive Esc: clear the queue, then abort.
	if err := s.rt.notify(map[string]any{"type": "clear_queue"}); err != nil {
		return err
	}
	return s.rt.notify(map[string]any{"type": "abort"})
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

func disposition(data json.RawMessage) string {
	var d struct {
		Disposition string `json:"disposition"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return ""
	}
	return d.Disposition
}
