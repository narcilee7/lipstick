// Package fake implements an in-process harness driver with scripted events.
// It is the conformance target for the harness contract and the stand-in for
// real drivers in host-layer tests.
package fake

import (
	"context"
	"fmt"
	"sync"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/protocol"
)

type ScriptStep struct {
	Delay int // steps to wait before emitting, 0 = immediate
	Event protocol.Event
}

type Driver struct {
	Caps    harness.CapabilitySet
	Version string
	mu      sync.Mutex
	runs    int
}

func New() *Driver {
	return &Driver{
		Version: "0.0.0-fake",
		Caps: harness.CapabilitySet{
			Streaming:   true,
			Steering:    "single",
			Approval:    "intercept",
			ModelSwitch: true,
		},
	}
}

func (d *Driver) Info() harness.ProviderInfo {
	return harness.ProviderInfo{
		Name:          "fake",
		Version:       d.Version,
		PinnedVersion: d.Version,
		Declared:      d.Caps,
	}
}

func (d *Driver) Start(_ context.Context, _ harness.RuntimeSpec) (harness.Runtime, error) {
	return &runtime{driver: d}, nil
}

type runtime struct {
	driver *Driver
	closed bool
}

func (r *runtime) Capabilities() harness.CapabilitySet { return r.driver.Caps }

func (r *runtime) NewSession(_ context.Context, spec harness.SessionSpec) (harness.BoundSession, error) {
	r.driver.mu.Lock()
	r.driver.runs++
	n := r.driver.runs
	r.driver.mu.Unlock()
	return &session{ref: harness.SessionRef{Driver: "fake", Value: fmt.Sprintf("%s-%d", spec.ID, n)}}, nil
}

func (r *runtime) Close(context.Context) error { r.closed = true; return nil }

type session struct {
	ref harness.SessionRef
}

func (s *session) Ref() harness.SessionRef { return s.ref }

func (s *session) Run(ctx context.Context, input protocol.Input) (harness.RunHandle, error) {
	events := make(chan protocol.Event, 16)
	h := &runHandle{events: events, done: make(chan struct{})}
	go func() {
		defer close(events)
		defer close(h.done)
		events <- protocol.Event{Type: protocol.EventSystemInit, Payload: protocol.SystemInitPayload{
			Harness: "fake", HarnessVersion: "0.0.0-fake", Model: "fake-model",
		}}
		var text string
		for _, m := range input.Messages {
			for _, b := range m.Content {
				if b.Type == protocol.BlockText {
					text += b.Text
				}
			}
		}
		events <- protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: text}}
		events <- protocol.Event{Type: protocol.EventTurnCompleted, Payload: protocol.TurnCompletedPayload{StopReason: "stop"}}
	}()
	return h, nil
}

func (s *session) Close(context.Context) error { return nil }

type runHandle struct {
	events chan protocol.Event
	done   chan struct{}
	result harness.RunResult
	err    error
}

func (h *runHandle) Events() <-chan protocol.Event { return h.events }

func (h *runHandle) Wait() (harness.RunResult, error) {
	<-h.done
	return h.result, h.err
}

func (h *runHandle) Cancel(ctx context.Context) error { return nil }

// compile-time contract checks
var (
	_ harness.Provider     = (*Driver)(nil)
	_ harness.Runtime      = (*runtime)(nil)
	_ harness.BoundSession = (*session)(nil)
	_ harness.RunHandle    = (*runHandle)(nil)
)
