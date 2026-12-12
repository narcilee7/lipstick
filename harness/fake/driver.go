// Package fake implements an in-process harness driver with scripted events.
// It is the conformance target for the harness contract and the stand-in for
// real drivers in host-layer tests.
package fake

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/protocol"
)

// ScriptStep is one scripted event. Delay is milliseconds to wait first.
type ScriptStep struct {
	Delay int
	Event protocol.Event
}

type Driver struct {
	Caps    harness.CapabilitySet
	Version string
	// Script is emitted after system_init and before the turn's answer. It
	// exists because the contract has shapes the default fake cannot produce
	// (a tool call with a result, the usage that pays for the turn), and a
	// suite that cannot produce them cannot check them.
	Script []ScriptStep
	mu     sync.Mutex
	runs   int
}

func New() *Driver {
	return &Driver{
		Version: "0.0.0-fake",
		// The fake mirrors the contract, not an engine: it streams and does
		// nothing else. Claiming steering, approvals or model switching here
		// would let host tests pass against capabilities no driver has.
		Caps: harness.CapabilitySet{Streaming: true},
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
	return &session{
		driver: r.driver,
		ref:    harness.SessionRef{Driver: "fake", Value: fmt.Sprintf("%s-%d", spec.ID, n)},
	}, nil
}

func (r *runtime) Close(context.Context) error { r.closed = true; return nil }

type session struct {
	driver *Driver
	ref    harness.SessionRef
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
		for _, step := range s.driver.script() {
			if step.Delay > 0 {
				time.Sleep(time.Duration(step.Delay) * time.Millisecond)
			}
			events <- step.Event
		}
		text := harness.PromptText(input)
		events <- protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: text}}
		events <- protocol.Event{Type: protocol.EventTurnCompleted, Payload: protocol.TurnCompletedPayload{StopReason: "stop"}}
	}()
	return h, nil
}

func (s *session) Close(context.Context) error { return nil }

func (d *Driver) script() []ScriptStep {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]ScriptStep(nil), d.Script...)
}

// ToolTurnScript is one tool call with a result and the usage that pays for it.
// The conformance suite drives the fake with this so the shared assertions run
// against a reference implementation, not only against real engines.
func ToolTurnScript() []ScriptStep {
	return []ScriptStep{
		{Event: protocol.Event{
			Type:     protocol.EventToolCall,
			CausedBy: "fake-call-1",
			Payload: protocol.ToolCallPayload{
				ToolCallID: "fake-call-1",
				Name:       "bash",
				Args:       json.RawMessage(`{"command":"ls"}`),
				Status:     protocol.ToolCallStarted,
			},
		}},
		{Event: protocol.Event{
			Type:     protocol.EventToolCall,
			CausedBy: "fake-call-1",
			Payload: protocol.ToolCallPayload{
				ToolCallID: "fake-call-1",
				Name:       "bash",
				Status:     protocol.ToolCallCompleted,
				Result:     "a.txt\n",
			},
		}},
		{Event: protocol.Event{
			Type:    protocol.EventUsage,
			Payload: protocol.UsagePayload{InputTokens: 120, OutputTokens: 8},
		}},
	}
}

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
