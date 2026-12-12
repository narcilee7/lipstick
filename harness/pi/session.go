package pi

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/lipstick-dev/lipstick/harness"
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

	h := newRunHandle(s.rt)
	if disposition(resp.Data) == "handled" {
		// An extension consumed the prompt; no run was started.
		h.finish(harness.RunResult{StopReason: "handled"}, nil)
		return h, nil
	}
	h.start()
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

var errProcessExited = errors.New("pi: process exited")

// runHandle pumps broker events into the consumer channel until the turn
// completes (agent_end -> EventTurnCompleted), the session ends, or the
// process exits.
type runHandle struct {
	rt     *runtime
	sub    chan protocol.Event
	events chan protocol.Event
	done   chan struct{}

	mu     sync.Once
	result harness.RunResult
	err    error
}

func newRunHandle(rt *runtime) *runHandle {
	h := &runHandle{
		rt:     rt,
		sub:    rt.broker.subscribe(),
		events: make(chan protocol.Event, 64),
		done:   make(chan struct{}),
	}
	return h
}

func (h *runHandle) start() {
	go h.pump()
}

func (h *runHandle) Events() <-chan protocol.Event { return h.events }

func (h *runHandle) Wait() (harness.RunResult, error) {
	<-h.done
	return h.result, h.err
}

func (h *runHandle) Cancel(ctx context.Context) error {
	// Pi resolves aborts naturally with agent_end; no wire-level cancel.
	return nil
}

func (h *runHandle) pump() {
	defer close(h.events)
	for {
		select {
		case ev, ok := <-h.sub:
			if !ok {
				h.finish(harness.RunResult{}, errProcessExited)
				return
			}
			h.events <- ev
			if ev.Type == protocol.EventTurnCompleted {
				h.finish(harness.RunResult{StopReason: "stop"}, nil)
				return
			}
		case <-h.rt.exited:
			for {
				select {
				case ev := <-h.sub:
					h.events <- ev
				default:
					h.finish(harness.RunResult{}, errProcessExited)
					return
				}
			}
		}
	}
}

func (h *runHandle) finish(result harness.RunResult, err error) {
	h.mu.Do(func() {
		h.result = result
		h.err = err
		h.rt.broker.unsubscribe(h.sub)
		close(h.done)
	})
}
