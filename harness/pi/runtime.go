package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/eventbus"
	"github.com/lipstick-dev/lipstick/internal/transport"
)

type response struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
}

type runtime struct {
	// version/model are reported in system_init.
	version string
	model   string

	caps     harness.CapabilitySet
	enc      *transport.Encoder
	encMu    sync.Mutex
	bus      *eventbus.Bus
	mu       sync.Mutex
	pending  map[string]chan response
	stash    map[string]response // responses arriving before their pending registration
	nextID   atomic.Int64
	exited   chan struct{}
	exitOnce sync.Once
	exitErr  error
	closeFn  func() // e.g. close the child process stdin for orderly shutdown
}

func newRuntime() *runtime {
	return &runtime{
		caps:    capabilities,
		bus:     eventbus.New(),
		pending: make(map[string]chan response),
		stash:   make(map[string]response),
		exited:  make(chan struct{}),
	}
}

// attach wires the runtime to a Pi RPC stream. Used by Start with process
// pipes and by tests with io.Pipe pairs.
func (r *runtime) attach(stdin io.Writer, stdout io.Reader) {
	r.enc = transport.NewEncoder(stdin)
	go r.readLoop(stdout)
}

func (r *runtime) Capabilities() harness.CapabilitySet { return r.caps }

func (r *runtime) NewSession(_ context.Context, spec harness.SessionSpec) (harness.BoundSession, error) {
	return &session{rt: r, id: spec.ID}, nil
}

func (r *runtime) Close(ctx context.Context) error {
	if r.closeFn != nil {
		r.closeFn()
	}
	return nil
}

func (r *runtime) Resume(ctx context.Context, ref harness.SessionRef) (harness.BoundSession, error) {
	resp, err := r.command(ctx, map[string]any{
		"type":        "switch_session",
		"sessionPath": ref.Value,
	})
	if err != nil {
		return nil, err
	}
	if !resp.Success {
		return nil, piError(resp)
	}
	return &session{rt: r, id: ref.Value}, nil
}

var _ harness.Runtime = (*runtime)(nil)
var _ harness.Resumable = (*runtime)(nil)

// command sends a command with a fresh id and waits for its response.
func (r *runtime) command(ctx context.Context, cmd map[string]any) (response, error) {
	id := fmt.Sprintf("lip-%d", r.nextID.Add(1))
	cmd["id"] = id

	ch := make(chan response, 1)
	r.mu.Lock()
	r.pending[id] = ch
	r.mu.Unlock()

	if err := r.send(cmd); err != nil {
		r.removePending(id)
		return response{}, err
	}

	// A response may have arrived between send and our wait (Pi can emit
	// correlated records eagerly); check the stash first.
	r.mu.Lock()
	if resp, ok := r.stash[id]; ok {
		delete(r.stash, id)
		r.mu.Unlock()
		return resp, nil
	}
	r.mu.Unlock()

	select {
	case resp := <-ch:
		return resp, nil
	case <-ctx.Done():
		r.removePending(id)
		return response{}, ctx.Err()
	case <-r.exited:
		r.removePending(id)
		return response{}, r.exitErr
	}
}

// notify sends a command without waiting for its response.
func (r *runtime) notify(cmd map[string]any) error {
	return r.send(cmd)
}

func (r *runtime) send(cmd map[string]any) error {
	r.encMu.Lock()
	defer r.encMu.Unlock()
	if err := r.enc.Encode(cmd); err != nil {
		return err
	}
	return r.enc.Flush()
}

func (r *runtime) removePending(key string) {
	r.mu.Lock()
	delete(r.pending, key)
	r.mu.Unlock()
}

func (r *runtime) readLoop(stdout io.Reader) {
	dec := transport.NewDecoder(stdout)
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			r.onExit(err)
			return
		}
		var head struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			continue
		}
		if head.Type == "response" {
			var resp response
			if err := json.Unmarshal(raw, &resp); err == nil {
				r.mu.Lock()
				ch := r.pending[resp.ID]
				if ch != nil {
					delete(r.pending, resp.ID)
				} else {
					r.stash[resp.ID] = resp
				}
				r.mu.Unlock()
				if ch != nil {
					ch <- resp
				}
			}
			continue
		}
		if ev, ok := convertEvent(raw); ok {
			r.bus.Publish(ev)
		}
	}
}

func (r *runtime) onExit(err error) {
	r.exitOnce.Do(func() {
		if err == nil {
			err = io.EOF
		}
		r.exitErr = err
		r.mu.Lock()
		for key, ch := range r.pending {
			ch <- response{Type: "response", Success: false, Error: err.Error()}
			delete(r.pending, key)
		}
		r.mu.Unlock()
		r.bus.CloseAll()
		close(r.exited)
	})
}

func piError(resp response) error {
	return &piDriverError{command: resp.Command, msg: resp.Error}
}

type piDriverError struct {
	command string
	msg     string
}

func (e *piDriverError) Error() string {
	return "pi: " + e.command + ": " + e.msg
}
