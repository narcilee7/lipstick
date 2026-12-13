package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/eventbus"
	"github.com/lipstick-dev/lipstick/internal/process"
	"github.com/lipstick-dev/lipstick/internal/transport"
	"github.com/lipstick-dev/lipstick/protocol"
)

type runtime struct {
	opts Options
	cwd  string
	env  map[string]string
	wrap harness.ProcessWrapper
	// version is the engine's self-reported version; caps is what this driver
	// wires (probed at Start for the version, narrowed never faked for caps).
	version string
	caps    harness.CapabilitySet

	// spawnFn is replaceable in tests; production spawns the real CLI.
	// It returns the process's stdin, stdout, and a wait function.
	spawnFn func(extraArgs []string) (stdin io.WriteCloser, stdout io.Reader, wait func() error, err error)

	stdin  io.WriteCloser
	enc    *transport.Encoder
	encMu  sync.Mutex
	bus    *eventbus.Bus
	exited chan struct{}

	mu        sync.Mutex
	sessionID string
	// toolNames remembers tool_use id → name. A tool_result frame carries only
	// the id, and a durable record without the tool's name is a replay that
	// says "tool_call completed" and nothing else.
	toolNames map[string]string
	// pending routes control_response frames back to their caller. Claude
	// blocks its turn until a permission request is answered, so these must be
	// correlated rather than fired and forgotten.
	pending map[string]chan json.RawMessage
	nextCtl atomic.Int64
}

func newRuntime(opts Options, cwd string) *runtime {
	rt := &runtime{
		opts:    opts,
		cwd:     cwd,
		version: "unknown",
		caps:    capabilities,
		bus:     eventbus.New(),
		exited:  make(chan struct{}),
		pending: make(map[string]chan json.RawMessage),
	}
	rt.spawnFn = rt.spawnReal
	return rt
}

// argv builds the CLI command line: the fixed stream-json flags, then the
// per-spawn extras (resume), then the definition-level arguments from the
// resource binder.
func (r *runtime) argv(extraArgs []string) []string {
	args := append([]string{
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
	}, extraArgs...)
	// NOTE: --permission-prompts host is deliberately NOT passed yet. With it
	// the CLI still decides permission prompts itself (measured on 2.1.318:
	// MCP tool use is denied with "you haven't granted it yet" and no
	// can_use_tool request is emitted), so enabling it would only change
	// behavior without giving us the decision. The control-channel code below
	// stays as the groundwork: the handshake and the reply shape match the
	// official SDK, so the day the CLI routes, this driver works.
	return append(args, r.opts.Args...)
}

func (r *runtime) spawnReal(extraArgs []string) (io.WriteCloser, io.Reader, func() error, error) {
	proc, err := process.Start(process.Spec{
		Path: r.opts.Path,
		Args: r.argv(extraArgs),
		Dir:  r.cwd,
		Env:  harness.EnvList(r.env),
		Wrap: process.Wrapper(r.wrap),
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return proc.Stdin(), proc.Stdout(), func() error { return proc.Wait() }, nil
}

// spawn starts the CLI process and wires its streams. Each spawn resets the
// event bus and exited signal — Resume relies on this.
func (r *runtime) spawn(extraArgs ...string) error {
	stdin, stdout, wait, err := r.spawnFn(extraArgs)
	if err != nil {
		return err
	}
	r.stdin = stdin
	r.enc = transport.NewEncoder(stdin)
	r.bus = eventbus.New()
	r.exited = make(chan struct{})
	go r.readLoop(stdout)
	// Declare host-side control support. Without this the CLI answers its own
	// permission prompts (measured: it denies instead of asking us), which is
	// why Approval was "none" before.
	r.declareControls()
	go func() {
		// The child's exit status is surfaced through the closed bus and
		// r.exited; the error itself has no caller to serve here.
		_ = wait()
		r.bus.CloseAll()
		close(r.exited)
	}()
	return nil
}

func (r *runtime) Capabilities() harness.CapabilitySet { return r.caps }

func (r *runtime) NewSession(ctx context.Context, spec harness.SessionSpec) (harness.BoundSession, error) {
	return &session{rt: r}, nil
}

// Resume respawns the process with --resume: the CLI binds sessions to
// processes, so continuing a conversation means a new process.
func (r *runtime) Resume(ctx context.Context, ref harness.SessionRef) (harness.BoundSession, error) {
	select {
	case <-r.exited:
	default:
		// Closing stdin requests orderly shutdown; wait for the stream to
		// end before the replacement process starts.
		if r.stdin != nil {
			r.stdin.Close()
		}
		<-r.exited
	}
	if err := r.spawn("--resume", ref.Value); err != nil {
		return nil, err
	}
	r.setSessionID(ref.Value)
	return &session{rt: r}, nil
}

func (r *runtime) Close(ctx context.Context) error {
	if r.stdin != nil {
		return r.stdin.Close()
	}
	return nil
}

func (r *runtime) write(v any) error {
	r.encMu.Lock()
	defer r.encMu.Unlock()
	if err := r.enc.Encode(v); err != nil {
		return err
	}
	return r.enc.Flush()
}

func (r *runtime) readLoop(stdout io.Reader) {
	dec := transport.NewDecoder(stdout)
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return
		}
		if handled := r.handleControl(raw); handled {
			continue
		}
		if evs := convert(raw, r.captureSessionID, r.version, r.caps, r.names()); len(evs) > 0 {
			for _, ev := range evs {
				r.bus.Publish(ev)
			}
		}
	}
}

// names exposes the tool_use id → name table under the runtime lock. The map
// is touched by the read loop only, but the lock also guards it for the tests
// that drive convert directly.
func (r *runtime) names() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.toolNames == nil {
		r.toolNames = make(map[string]string)
	}
	return r.toolNames
}

func (r *runtime) captureSessionID(id string) {
	if id == "" {
		return
	}
	r.mu.Lock()
	r.sessionID = id
	r.mu.Unlock()
}

func (r *runtime) setSessionID(id string) { r.captureSessionID(id) }

func (r *runtime) currentSessionID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessionID
}

var _ harness.Runtime = (*runtime)(nil)
var _ harness.Resumable = (*runtime)(nil)

// --- control channel (stream-json control_request / control_response) ---
//
// The CLI keeps permission decisions to itself unless the host declares that it
// can answer them. Declaring is an `initialize` control request; afterwards a
// tool that needs permission arrives as a `can_use_tool` request and the turn
// blocks until we reply. That is the difference between Approval "none" and
// "intercept".

// controlFrame is the envelope both directions share.
type controlFrame struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id,omitempty"`
	Request   json.RawMessage `json:"request,omitempty"`
	Response  json.RawMessage `json:"response,omitempty"`
}

// inferControlResult carries the subtype and correlation id of a response.
type inferControlResult struct {
	Subtype   string          `json:"subtype"`
	RequestID string          `json:"request_id"`
	Response  json.RawMessage `json:"response,omitempty"`
	Error     string          `json:"error,omitempty"`
}

// declareControls announces host-side control support and waits briefly for the
// acknowledgement.
//
// The wait is bounded on purpose: older CLIs ignore the request, and a start
// that blocks forever because a peer stayed silent is worse than one that falls
// back to engine-decided permissions.
func (r *runtime) declareControls() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// The payload mirrors what the official SDK announces. An empty object was
	// accepted silently but left the CLI treating it as a non-host, which is
	// why permission prompts still never reached us.
	_, _ = r.control(ctx, "initialize", map[string]any{
		"hooks":                 map[string]any{},
		"sdkMcpServers":         []any{},
		"sdkMcpServerConfigs":   map[string]any{},
		"sdkMcpServerManifests": map[string]any{},
	})
}

// control sends one control request and waits for its response.
func (r *runtime) control(ctx context.Context, subtype string, request any) (json.RawMessage, error) {
	id := fmt.Sprintf("lip-ctl-%d", r.nextCtl.Add(1))
	ch := make(chan json.RawMessage, 1)
	r.mu.Lock()
	r.pending[id] = ch
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
	}()

	fields := map[string]any{"subtype": subtype}
	if m, ok := request.(map[string]any); ok {
		for k, v := range m {
			fields[k] = v
		}
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	if err := r.write(controlFrame{Type: "control_request", RequestID: id, Request: body}); err != nil {
		return nil, err
	}
	select {
	case raw := <-ch:
		return raw, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-r.exited:
		return nil, io.EOF
	}
}

// handleControl consumes control frames and reports whether the message was one.
func (r *runtime) handleControl(raw json.RawMessage) bool {
	var kind struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &kind); err != nil {
		return false
	}
	switch kind.Type {
	case "control_response":
		var frame struct {
			Response inferControlResult `json:"response"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			return true
		}
		r.mu.Lock()
		ch, ok := r.pending[frame.Response.RequestID]
		r.mu.Unlock()
		if ok {
			select {
			case ch <- frame.Response.Response:
			default:
			}
		}
		return true
	case "control_request":
		var frame controlFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			return true
		}
		go r.answerControl(frame)
		return true
	default:
		return false
	}
}

// answerControl replies to a permission request. Unknown subtypes are left
// unanswered on purpose: the SDK does the same for requests addressed to a
// different host, and inventing a reply could approve something by accident.
func (r *runtime) answerControl(frame controlFrame) {
	var req struct {
		Subtype  string          `json:"subtype"`
		ToolName string          `json:"tool_name"`
		Input    json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(frame.Request, &req); err != nil {
		return
	}
	if req.Subtype != "can_use_tool" {
		return
	}

	decision := protocol.DecisionDeny
	if r.opts.Approval != nil {
		decision = r.opts.Approval(context.Background(), protocol.ApprovalRequestPayload{
			ApprovalID: frame.RequestID,
			Kind:       protocol.ApprovalToolCall,
			Title:      req.ToolName,
			Detail:     req.Input,
		})
	}
	result := map[string]any{"behavior": "deny", "message": "denied by policy"}
	switch decision {
	case protocol.DecisionAllow, protocol.DecisionAllowOnce, protocol.DecisionAllowSession:
		result = map[string]any{"behavior": "allow"}
	case protocol.DecisionCancel:
		result = map[string]any{"behavior": "deny", "message": "canceled by the user"}
	}

	body, err := json.Marshal(result)
	if err != nil {
		return
	}
	_ = r.write(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": frame.RequestID,
			"response":   json.RawMessage(body),
		},
	})
}
