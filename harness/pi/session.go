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

// announce publishes the system_init snapshot for this run.
//
// It must be called after runwatch subscribes: the bus does not buffer for late
// subscribers, so an init published before the handle exists is lost and the
// run would start with no snapshot.
func (s *session) announce() {
	s.rt.bus.Publish(protocol.Event{
		Type: protocol.EventSystemInit,
		Payload: &protocol.SystemInitPayload{
			Harness:        "pi",
			HarnessVersion: s.rt.version,
			Model:          s.rt.model,
			Capabilities: map[string]bool{
				"streaming":      true,
				"session_resume": true,
				"steering":       true,
				"custom_tools":   true,
			},
		},
	})
}

func (s *session) Ref() harness.SessionRef {
	return harness.SessionRef{Driver: "pi", Value: s.id}
}

func (s *session) Run(ctx context.Context, input protocol.Input) (harness.RunHandle, error) {
	// Subscribe before prompting. Pi starts streaming as soon as the prompt is
	// accepted, so any event published between the command and the
	// subscription is lost — the run would arrive missing its first deltas.
	h := runwatch.Start(s.rt.bus, s.rt.exited)
	// The contract says every run opens with a system_init snapshot. Pi has no
	// init frame, so the driver synthesizes one — after the subscription, so it
	// is the first event the consumer sees.
	s.announce()

	resp, err := s.rt.command(ctx, map[string]any{
		"type":    "prompt",
		"message": harness.PromptText(input),
	})
	if err != nil {
		h.Finish(harness.RunResult{}, err)
		return nil, err
	}
	if !resp.Success {
		perr := piError(resp)
		h.Finish(harness.RunResult{}, perr)
		return nil, perr
	}
	if disposition(resp.Data) == "handled" {
		// An extension consumed the prompt; no run was started. Finish
		// authoritatively so a process exit cannot rewrite "handled" into
		// "stream ended".
		h.Finish(harness.RunResult{StopReason: "handled"}, nil)
		return h, nil
	}
	return h, nil
}

func (s *session) Steer(ctx context.Context, input protocol.Input) error {
	return s.rt.notify(map[string]any{
		"type":    "steer",
		"message": harness.PromptText(input),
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

func disposition(data json.RawMessage) string {
	var d struct {
		Disposition string `json:"disposition"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return ""
	}
	return d.Disposition
}
