package claude

import (
	"context"
	"encoding/json"
	"io"
	"sync"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/eventbus"
	"github.com/lipstick-dev/lipstick/internal/process"
	"github.com/lipstick-dev/lipstick/internal/transport"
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
}

func newRuntime(opts Options, cwd string) *runtime {
	rt := &runtime{
		opts:    opts,
		cwd:     cwd,
		version: "unknown",
		caps:    capabilities,
		bus:     eventbus.New(),
		exited:  make(chan struct{}),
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
		if evs := convertMessage(raw, r.captureSessionID, r.version, r.caps); len(evs) > 0 {
			for _, ev := range evs {
				r.bus.Publish(ev)
			}
		}
	}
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
