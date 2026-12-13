// Package runwatch implements the RunHandle lifecycle shared by drivers:
// pump bus events to the consumer until the turn completes, the event
// stream ends, or the process exits.
package runwatch

import (
	"context"
	"errors"
	"sync"
	"time"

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

	once sync.Once

	mu       sync.Mutex
	result   harness.RunResult
	err      error
	recorded bool
	// authoritative is set by Finish (a driver telling us how the run
	// ended) and must not be overwritten by the exit watcher, which only
	// knows the stream died.
	authoritative bool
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
//
// When no run was started at all, prefer Completed: starting a pump only to
// finish it immediately races the exit watcher, and the exit wins about half
// the time, turning "handled" into ErrStreamEnded.
//
// Finish is authoritative: if the exit watcher already reported
// ErrStreamEnded, the caller-provided outcome still wins, because the driver
// knows what the engine said and the watcher only knows the pipe closed.
func (h *Handle) Finish(result harness.RunResult, err error) {
	h.finish(result, err, true)
}

// Completed returns a handle that is already finished: the driver accepted the
// input but no run was started, so there is no stream to pump.
func Completed(result harness.RunResult) *Handle {
	h := &Handle{
		events: make(chan protocol.Event, 64),
		done:   make(chan struct{}),
	}
	close(h.events)
	h.result = result
	close(h.done)
	return h
}

func (h *Handle) pump(exited <-chan struct{}) {
	defer close(h.events)
	for {
		select {
		case ev, ok := <-h.sub:
			if !ok {
				h.finish(harness.RunResult{}, ErrStreamEnded, false)
				return
			}
			// A consumer that stops reading must not be able to hide the
			// process dying: forward with an escape hatch instead of a bare
			// blocking send.
			if !h.forward(ev, exited) {
				return
			}
			if ev.Type == protocol.EventTurnCompleted {
				h.finish(harness.RunResult{StopReason: "stop"}, nil, false)
				return
			}
		case <-exited:
			// The process can die while its last events are still in flight
			// (a transcript that ends right after its final line does exactly
			// this). A non-blocking drain loses them; wait briefly instead.
			if h.drainGrace(defaultExitGrace) {
				// The turn completed just as the process exited: that is a
				// normal ending, not a lost stream.
				h.finish(harness.RunResult{StopReason: "stop"}, nil, true)
			} else {
				h.finish(harness.RunResult{}, ErrStreamEnded, false)
			}
			return
		case <-h.done:
			h.drain()
			return
		}
	}
}

// forward delivers one event to the consumer, giving up if the run ends first.
func (h *Handle) forward(ev protocol.Event, exited <-chan struct{}) bool {
	select {
	case h.events <- ev:
		return true
	case <-h.done:
		return false
	case <-exited:
		// The process may exit while a final event is in flight. Abandoning
		// the event here loses the last message of a fast run (a real flake:
		// the turn completed but the answer vanished), so deliver it best-
		// effort — and then drain, because "the process exited" does not mean
		// "the subscription is empty": turn_completed is often published in the
		// same breath as the exit and is still sitting in the channel. Judging
		// that a lost stream turned a finished run into a reported failure.
		select {
		case h.events <- ev:
		default:
		}
		// The event in hand may be the completion itself: the process exited
		// just after publishing its last frame, which is how a fast run looks.
		if ev.Type == protocol.EventTurnCompleted || h.drainGrace(defaultExitGrace) {
			h.finish(harness.RunResult{StopReason: "stop"}, nil, true)
		} else {
			h.finish(harness.RunResult{}, ErrStreamEnded, false)
		}
		return false
	}
}

func (h *Handle) drain() {
	for {
		select {
		case ev := <-h.sub:
			select {
			case h.events <- ev:
			default:
				// Draining is best-effort by construction: the run is over.
			}
		default:
			return
		}
	}
}

// finish records the outcome. A non-authoritative result (stream ended) never
// overwrites an authoritative one, and only the first outcome closes the handle.
func (h *Handle) finish(result harness.RunResult, err error, authoritative bool) {
	h.mu.Lock()
	switch {
	case h.authoritative:
		// A driver outcome already landed; a late stream close adds nothing.
	case authoritative || !h.recorded:
		h.result, h.err = result, err
		h.recorded = true
		h.authoritative = authoritative
	}
	h.mu.Unlock()

	h.once.Do(func() {
		h.bus.Unsubscribe(h.sub)
		close(h.done)
	})
}

var _ harness.RunHandle = (*Handle)(nil)

// defaultExitGrace is how long the pump keeps forwarding events after the
// process exit before declaring the stream ended. Long enough to cover
// in-flight pipe writes, short enough not to delay Wait meaningfully.
const defaultExitGrace = 100 * time.Millisecond

// drainGrace forwards whatever arrives within d and reports whether the turn
// completed while draining.
func (h *Handle) drainGrace(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-h.sub:
			if !ok {
				return false
			}
			select {
			case h.events <- ev:
			default:
			}
			if ev.Type == protocol.EventTurnCompleted {
				return true
			}
		case <-timer.C:
			return false
		}
	}
}
