package runwatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/eventbus"
	"github.com/lipstick-dev/lipstick/protocol"
)

// The handle decides, for every driver, when a turn is over and whether the
// ending was a completion or a dead pipe. None of that is visible in a driver's
// own tests, and it had no tests of its own — which is why this file exists.

func collect(t *testing.T, h *Handle) []protocol.Event {
	t.Helper()
	var out []protocol.Event
	for ev := range h.Events() {
		out = append(out, ev)
	}
	return out
}

func TestTurnCompletionEndsTheRun(t *testing.T) {
	bus := eventbus.New()
	h := Start(bus, nil)

	go func() {
		bus.Publish(protocol.Event{Type: protocol.EventTextDelta})
		bus.Publish(protocol.Event{Type: protocol.EventTurnCompleted})
		// Published after the turn ended: the run is already over.
		bus.Publish(protocol.Event{Type: protocol.EventTextDelta})
	}()

	events := collect(t, h)
	res, err := h.Wait()
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if res.StopReason != "stop" {
		t.Fatalf("result = %+v", res)
	}
	if len(events) != 2 || events[1].Type != protocol.EventTurnCompleted {
		t.Fatalf("events = %v, want text_delta then turn_completed", events)
	}
}

// A stream that closes without a turn completion is a dead harness, and the
// host reports it as an error rather than a quiet success.
func TestStreamEndWithoutCompletionIsAnError(t *testing.T) {
	bus := eventbus.New()
	h := Start(bus, nil)
	go func() {
		bus.Publish(protocol.Event{Type: protocol.EventTextDelta})
		bus.CloseAll()
	}()

	collect(t, h)
	if _, err := h.Wait(); !errors.Is(err, ErrStreamEnded) {
		t.Fatalf("err = %v, want ErrStreamEnded", err)
	}
}

// Finish is authoritative: the driver knows what the engine said, the exit
// watcher only knows the pipe closed. A late stream end must not overwrite it.
func TestDriverFinishSurvivesALateStreamEnd(t *testing.T) {
	bus := eventbus.New()
	exited := make(chan struct{})
	h := Start(bus, exited)

	h.Finish(harness.RunResult{StopReason: "handled"}, nil)
	close(exited)

	if _, err := h.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if _, err := h.Wait(); err != nil {
		t.Fatalf("second Wait: %v", err)
	}
}

// The process can exit while its final events are still in flight. Dropping
// them loses the last message of a fast run, which is a real failure mode for
// transcript playback.
func TestExitKeepsEventsStillInFlight(t *testing.T) {
	bus := eventbus.New()
	exited := make(chan struct{})
	h := Start(bus, exited)

	go func() {
		bus.Publish(protocol.Event{Type: protocol.EventTextDelta})
		bus.Publish(protocol.Event{Type: protocol.EventTurnCompleted})
		close(exited)
	}()

	events := collect(t, h)
	if len(events) == 0 || events[len(events)-1].Type != protocol.EventTurnCompleted {
		t.Fatalf("events = %v, want the completion delivered", events)
	}
	if _, err := h.Wait(); err != nil {
		t.Fatalf("a turn that completed as the process exited is not a lost stream: %v", err)
	}
}

// A process that dies mid-turn reports the stream end, and the consumer still
// gets everything that arrived before it.
func TestExitMidTurnEndsWithAnError(t *testing.T) {
	bus := eventbus.New()
	exited := make(chan struct{})
	h := Start(bus, exited)

	go func() {
		bus.Publish(protocol.Event{Type: protocol.EventTextDelta})
		close(exited)
	}()

	events := collect(t, h)
	if len(events) != 1 {
		t.Fatalf("events = %v", events)
	}
	if _, err := h.Wait(); !errors.Is(err, ErrStreamEnded) {
		t.Fatalf("err = %v, want ErrStreamEnded", err)
	}
}

// Cancel is documented as a no-op at this level: drivers interrupt through
// session commands. If it ever starts ending runs, this test says so.
func TestCancelDoesNotEndTheRun(t *testing.T) {
	bus := eventbus.New()
	h := Start(bus, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := h.Cancel(ctx); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case <-h.done:
		t.Fatal("Cancel ended the run")
	case <-time.After(50 * time.Millisecond):
	}
	bus.Publish(protocol.Event{Type: protocol.EventTurnCompleted})
	collect(t, h)
	if _, err := h.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}

// Completed exists for "the input was accepted but no run started": there is no
// stream, and Wait must answer immediately rather than wait for one.
func TestCompletedIsAlreadyFinished(t *testing.T) {
	h := Completed(harness.RunResult{StopReason: "handled"})
	res, err := h.Wait()
	if err != nil || res.StopReason != "handled" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if evs := collect(t, h); len(evs) != 0 {
		t.Fatalf("events = %v", evs)
	}
}
