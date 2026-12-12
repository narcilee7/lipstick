// Package runwatch implements the RunHandle lifecycle shared by drivers:
// pump bus events to the consumer until the turn completes, the event
// stream ends, or the process exits.
package runwatch

import (
	"context"
	"errors"
	"sync"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/eventbus"
	"github.com/lipstick-dev/lipstick/protocol"
)

// ErrStreamEnded is reported by Wait when the run ended because the event
// stream closed (process exit or session teardown), not via turn completion.
var ErrStreamEnded = errors.New("runwatch: event stream ended")

type Handle struct {
	bus    *eventbus.Bus
	sub    chan protocol.Event
	events chan protocol.Event
	done   chan struct{}

	once   sync.Once
	result harness.RunResult
	err    error
}

func Start(bus *eventbus.Bus, exited <-chan struct{}) *Handle {
	h := &Handle{
		bus:    bus,
		sub:    bus.Subscribe(),
		events: make(chan protocol.Event, 64),
		done:   make(chan struct{}),
	}
	go h.pump(exited)
	return h
}

func (h *Handle) Events() <-chan protocol.Event { return h.events }

func (h *Handle) Wait() (harness.RunResult, error) {
	<-h.done
	return h.result, h.err
}

// Cancel is a no-op at this level: drivers interrupt via their session-level
// commands (abort, turn/interrupt), which resolve the run through the event
// stream. Wire-level cancel-on-context remains a driver concern.
func (h *Handle) Cancel(ctx context.Context) error { return nil }

// Finish completes the run from the outside (e.g. the harness accepted the
// input but started no run). Safe to call concurrently with the pump.
func (h *Handle) Finish(result harness.RunResult, err error) {
	h.finish(result, err)
}

func (h *Handle) pump(exited <-chan struct{}) {
	defer close(h.events)
	for {
		select {
		case ev, ok := <-h.sub:
			if !ok {
				h.finish(harness.RunResult{}, ErrStreamEnded)
				return
			}
			h.events <- ev
			if ev.Type == protocol.EventTurnCompleted {
				h.finish(harness.RunResult{StopReason: "stop"}, nil)
				return
			}
		case <-exited:
			h.drain()
			h.finish(harness.RunResult{}, ErrStreamEnded)
			return
		case <-h.done:
			h.drain()
			return
		}
	}
}

func (h *Handle) drain() {
	for {
		select {
		case ev := <-h.sub:
			h.events <- ev
		default:
			return
		}
	}
}

func (h *Handle) finish(result harness.RunResult, err error) {
	h.once.Do(func() {
		h.result = result
		h.err = err
		h.bus.Unsubscribe(h.sub)
		close(h.done)
	})
}

var _ harness.RunHandle = (*Handle)(nil)
