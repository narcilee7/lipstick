// Package process supervises harness child processes: stdout/stdin piping,
// separate stderr capture, orderly shutdown, and whole process-group
// termination so grandchildren do not outlive the harness.
package process

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"sync"
	"time"
)

const stderrCaptureLimit = 64 * 1024

// Wrapper prepares a command for sandboxed execution (see sandbox.Backend).
// The returned cleanup runs after the process exits, whether it succeeded or
// not; returning a nil cleanup is allowed.
type Wrapper func(cmd *exec.Cmd) (*exec.Cmd, func(), error)

type Spec struct {
	Path string
	Args []string
	Dir  string
	// Env replaces the environment when non-nil (nil inherits).
	Env []string
	// Wrap, when set, rewrites the command before it starts. It is how a
	// harness process runs inside an OS sandbox without the driver knowing
	// that a sandbox exists.
	Wrap Wrapper
}

type Proc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
	stderr *captureBuffer

	waitOnce sync.Once
	waitErr  error
	waitDone chan struct{}
	cleanup  func()
}

func Start(spec Spec) (*Proc, error) {
	cmd := exec.Command(spec.Path, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = spec.Env
	if spec.Wrap != nil {
		wrapped, cleanup, err := spec.Wrap(cmd)
		if err != nil {
			return nil, err
		}
		if wrapped == nil {
			return nil, errors.New("process: wrapper returned no command")
		}
		// The wrapper may build a new command from scratch; carry over the
		// fields it is not expected to know about.
		if wrapped.Dir == "" {
			wrapped.Dir = cmd.Dir
		}
		if wrapped.Env == nil {
			wrapped.Env = cmd.Env
		}
		cmd = wrapped
		return startCmd(cmd, cleanup)
	}
	return StartCmd(cmd)
}

// Prepare gives a command the same supervision Start applies — its own process
// group and, on Linux, death with the parent — for callers that must start it
// themselves (the MCP command transport owns its own Start).
//
// Without it a stdio MCP server is a child of lipstick that nothing can reach:
// no group to signal, no parent-death signal, so a hard death of lipstick leaves
// it running with the credentials it was handed.
func Prepare(cmd *exec.Cmd) { applySysProcAttr(cmd) }

// StartCmd starts an already-constructed command (for example one wrapped by
// a sandbox backend) under the same process-group supervision as Start.
// cmd.Stdout must be nil: StartCmd owns the stdout pipe and exposes it via
// Proc.Stdout.
func StartCmd(cmd *exec.Cmd) (*Proc, error) { return startCmd(cmd, nil) }

func startCmd(cmd *exec.Cmd, cleanup func()) (*Proc, error) {
	applySysProcAttr(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &Proc{
		cmd:      cmd,
		stdin:    stdin,
		stderr:   &captureBuffer{limit: stderrCaptureLimit},
		waitDone: make(chan struct{}),
		cleanup:  cleanup,
	}
	if cmd.Stderr == nil {
		cmd.Stderr = p.stderr
	}
	// The command's Stdout is handed to the caller before Start so the
	// consumer never races the wait loop.
	p.stdout = stdout

	// Start and Wait happen on one goroutine locked to its OS thread, and it
	// does not return until the child exits.
	//
	// This is not fussiness: the parent-death signal (parentdeath_linux.go) is
	// delivered when the *thread* that created the child dies, not when the
	// process does. Go retires idle threads, so starting from an arbitrary
	// goroutine gets the child killed milliseconds later — measured on this
	// branch, where every `lipstick run` against a real engine failed with
	// "run: write |1: file already closed". Keeping the spawning thread alive
	// for the child's lifetime is what makes the guarantee real.
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			if cleanup != nil {
				cleanup()
			}
			started <- err
			return
		}
		started <- nil
		p.waitOnce.Do(func() {
			p.waitErr = cmd.Wait()
			if cleanup != nil {
				cleanup()
			}
			close(p.waitDone)
		})
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return p, nil
}

// PID is the supervised process's id, and with it the id of its process group
// (Start makes the child a group leader). Callers use it for logs and for
// asserting cleanup; they must not signal it themselves.
func (p *Proc) PID() int {
	if p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

// Stdout returns the process stdout stream.
func (p *Proc) Stdout() io.Reader { return p.stdout }

// Stdin returns the process stdin. Closing it requests an orderly shutdown
// for well-behaved harnesses.
func (p *Proc) Stdin() io.WriteCloser { return p.stdin }

// Wait blocks until the process exits and reports its exit status.
func (p *Proc) Wait() error {
	<-p.waitDone
	return p.waitErr
}

// StderrTail returns the captured stderr, oldest bytes first.
func (p *Proc) StderrTail() string { return p.stderr.String() }

// Terminate requests shutdown and escalates: close stdin, wait grace,
// signal the whole process group, wait grace again, then kill the group.
func (p *Proc) Terminate(grace time.Duration) error {
	_ = p.stdin.Close() // best-effort: the child may have exited already

	if p.waitExit(grace) {
		return p.Wait()
	}
	if err := signalGroup(p.cmd, false); err != nil && !errors.Is(err, errProcessDone) {
		// group signal failure is not fatal; continue escalation
		_ = err
	}
	if p.waitExit(grace) {
		return p.Wait()
	}
	if err := signalGroup(p.cmd, true); err != nil && !errors.Is(err, errProcessDone) {
		return err
	}
	return p.Wait()
}

func (p *Proc) waitExit(d time.Duration) bool {
	select {
	case <-p.waitDone:
		return true
	case <-time.After(d):
		return false
	}
}

type captureBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (b *captureBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Write(p)
	if b.buf.Len() > b.limit {
		drop := b.buf.Len() - b.limit
		b.buf.Next(drop)
	}
	return len(p), nil
}

func (b *captureBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
