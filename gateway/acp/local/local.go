// Package local implements the ACP client-side capability ports with real file
// and process access, confined to a set of roots.
//
// It exists for one reason: when an external ACP agent asks its client to read a
// file or run a command, that request must land inside the boundary we already
// enforce for our own harness (ADR-0011). An ACP agent asking for /etc/passwd or
// `curl` to an arbitrary host is exactly the case this package refuses.
package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lipstick-dev/lipstick/gateway/acp"
)

// ErrOutsideRoots is returned for any path that resolves outside the allowed
// roots. It is deliberately a single sentinel: callers should not be able to
// probe the filesystem through differentiated errors.
var ErrOutsideRoots = errors.New("acp/local: path is outside the allowed roots")

// FS is a confined file service.
//
// Confinement is checked after resolving symlinks, so `link -> /etc` does not
// become a hole. Writes resolve the parent directory for the same reason.
type FS struct {
	Roots []string
}

var _ acp.FileSystem = (*FS)(nil)

// NewFS builds a file service over the given roots. Paths are resolved lexically
// once at construction so later comparisons are stable.
func NewFS(roots ...string) (*FS, error) {
	if len(roots) == 0 {
		return nil, errors.New("acp/local: at least one root is required")
	}
	resolved := make([]string, 0, len(roots))
	for _, r := range roots {
		abs, err := filepath.Abs(r)
		if err != nil {
			return nil, fmt.Errorf("acp/local: root %q: %w", r, err)
		}
		// Resolve the root itself: a root under /tmp/... may be a symlink
		// (/tmp -> /private/tmp on macOS), and without this every path inside
		// it would look like an escape.
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		}
		resolved = append(resolved, abs)
	}
	return &FS{Roots: resolved}, nil
}

// ReadTextFile implements acp.FileSystem.
func (f *FS) ReadTextFile(_ context.Context, req acp.ReadFileRequest) (string, error) {
	path, err := f.resolve(req.Path, false)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if req.Line == nil && req.Limit == nil {
		return string(data), nil
	}
	lines := strings.Split(string(data), "\n")
	start := 0
	if req.Line != nil && *req.Line > 0 {
		start = *req.Line - 1 // ACP lines are 1-based
	}
	if start > len(lines) {
		start = len(lines)
	}
	end := len(lines)
	if req.Limit != nil && *req.Limit > 0 && start+*req.Limit < end {
		end = start + *req.Limit
	}
	return strings.Join(lines[start:end], "\n"), nil
}

// WriteTextFile implements acp.FileSystem.
func (f *FS) WriteTextFile(_ context.Context, req acp.WriteFileRequest) error {
	path, err := f.resolve(req.Path, true)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(req.Content), 0o644)
}

// resolve confines a path to the roots. create reports whether the final path may
// not exist yet (a write), in which case the parent directory is resolved
// instead.
func (f *FS) resolve(p string, create bool) (string, error) {
	if p == "" {
		return "", errors.New("acp/local: empty path")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	target := abs
	if create {
		target = filepath.Dir(abs)
	} else {
		// Resolve the target itself so symlinked files cannot point outside.
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			target = real
		}
	}
	if create {
		if real, err := filepath.EvalSymlinks(target); err == nil {
			target = real
		}
	}
	for _, root := range f.Roots {
		if target == root || strings.HasPrefix(target, root+string(os.PathSeparator)) {
			if create {
				return filepath.Join(target, filepath.Base(abs)), nil
			}
			return target, nil
		}
	}
	return "", ErrOutsideRoots
}

// Wrapper adapts a process command into the sandbox. Returning a no-op cleanup is
// fine; returning an error refuses the command.
type Wrapper func(cmd *exec.Cmd) (cleanup func() error, err error)

// Terminals runs commands for an external agent.
//
// The wrapper is where lipstick's sandbox enters: without one, commands run
// directly on the host, which is why NewTerminals requires an explicit choice.
type Terminals struct {
	// Dir is the default working directory when the agent does not ask for
	// one. It is also the confinement root for cwd.
	Dir string
	// Wrap optionally routes the command through the sandbox.
	Wrap Wrapper
	// OutputLimit caps captured output per terminal. Default 64 KiB.
	OutputLimit int

	mu     sync.Mutex
	terms  map[string]*terminal
	nextID int
}

type terminal struct {
	cmd     *exec.Cmd
	buf     *lockedBuffer
	limit   int
	done    chan struct{}
	exit    acp.TerminalExit
	cleanup func() error
}

var _ acp.Terminals = (*Terminals)(nil)

// NewTerminals builds a terminal service.
func NewTerminals(dir string, wrap Wrapper) (*Terminals, error) {
	if dir == "" {
		return nil, errors.New("acp/local: terminals need a working directory")
	}
	return &Terminals{Dir: dir, Wrap: wrap, OutputLimit: 64 << 10, terms: make(map[string]*terminal)}, nil
}

// Create implements acp.Terminals.
func (t *Terminals) Create(ctx context.Context, req acp.TerminalCreateRequest) (string, error) {
	if req.Command == "" {
		return "", errors.New("acp/local: empty command")
	}
	dir := t.Dir
	if req.Cwd != "" {
		// The agent may not choose a working directory outside the session.
		abs, err := filepath.Abs(req.Cwd)
		if err != nil {
			return "", err
		}
		if !t.insideRoot(abs) {
			return "", ErrOutsideRoots
		}
		dir = abs
	}

	cmd := exec.CommandContext(ctx, req.Command, req.Args...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	for _, e := range req.Env {
		cmd.Env = append(cmd.Env, e.Name+"="+e.Value)
	}
	// Own process group so kill takes the whole tree, not just the shell.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var cleanup func() error
	if t.Wrap != nil {
		c, err := t.Wrap(cmd)
		if err != nil {
			return "", err
		}
		cleanup = c
	}

	limit := t.OutputLimit
	if req.OutputByteLimit != nil && int(*req.OutputByteLimit) > 0 && int(*req.OutputByteLimit) < limit {
		limit = int(*req.OutputByteLimit)
	}
	buf := &lockedBuffer{limit: limit}
	cmd.Stdout = buf
	cmd.Stderr = buf

	if err := cmd.Start(); err != nil {
		if cleanup != nil {
			_ = cleanup()
		}
		return "", err
	}

	term := &terminal{cmd: cmd, buf: buf, limit: limit, done: make(chan struct{}), cleanup: cleanup}
	go func() {
		err := cmd.Wait()
		term.exit = exitOf(cmd, err)
		close(term.done)
	}()

	t.mu.Lock()
	t.nextID++
	id := fmt.Sprintf("term-%d", t.nextID)
	t.terms[id] = term
	t.mu.Unlock()
	return id, nil
}

// Output implements acp.Terminals.
func (t *Terminals) Output(_ context.Context, _, terminalID string) (acp.TerminalOutput, error) {
	term, err := t.lookup(terminalID)
	if err != nil {
		return acp.TerminalOutput{}, err
	}
	out, truncated := term.buf.snapshot()
	res := acp.TerminalOutput{Output: out, Truncated: truncated}
	select {
	case <-term.done:
		exit := term.exit
		res.ExitStatus = &exit
	default:
	}
	return res, nil
}

// WaitForExit implements acp.Terminals.
func (t *Terminals) WaitForExit(ctx context.Context, _, terminalID string) (acp.TerminalExit, error) {
	term, err := t.lookup(terminalID)
	if err != nil {
		return acp.TerminalExit{}, err
	}
	select {
	case <-term.done:
		return term.exit, nil
	case <-ctx.Done():
		return acp.TerminalExit{}, ctx.Err()
	}
}

// Kill implements acp.Terminals: the whole process group goes, so a shell's
// children cannot survive their parent.
func (t *Terminals) Kill(_ context.Context, _, terminalID string) error {
	term, err := t.lookup(terminalID)
	if err != nil {
		return err
	}
	select {
	case <-term.done:
		return nil
	default:
	}
	if term.cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-term.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		// Fall back to the process itself (no group, e.g. after a setuid
		// boundary); still better than leaving it running.
		_ = term.cmd.Process.Kill()
	}
	select {
	case <-term.done:
	case <-time.After(2 * time.Second):
	}
	return nil
}

// Release implements acp.Terminals: terminate if still running, then forget it.
func (t *Terminals) Release(ctx context.Context, sessionID, terminalID string) error {
	if err := t.Kill(ctx, sessionID, terminalID); err != nil {
		return err
	}
	t.mu.Lock()
	term, ok := t.terms[terminalID]
	if ok {
		delete(t.terms, terminalID)
	}
	t.mu.Unlock()
	if ok && term.cleanup != nil {
		return term.cleanup()
	}
	return nil
}

// Close releases every terminal.
func (t *Terminals) Close(ctx context.Context) error {
	t.mu.Lock()
	ids := make([]string, 0, len(t.terms))
	for id := range t.terms {
		ids = append(ids, id)
	}
	t.mu.Unlock()
	var first error
	for _, id := range ids {
		if err := t.Release(ctx, "", id); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (t *Terminals) lookup(id string) (*terminal, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	term, ok := t.terms[id]
	if !ok {
		return nil, fmt.Errorf("acp/local: unknown terminal %q", id)
	}
	return term, nil
}

func (t *Terminals) insideRoot(p string) bool {
	root := t.Dir
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return p == root || strings.HasPrefix(p, root+string(os.PathSeparator))
}

func exitOf(cmd *exec.Cmd, err error) acp.TerminalExit {
	code := 0
	if err != nil {
		code = 1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
			if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return acp.TerminalExit{Signal: status.Signal().String()}
			}
		}
	}
	_ = cmd
	return acp.TerminalExit{ExitCode: &code}
}

// lockedBuffer keeps the last `limit` bytes of output. Agents can produce
// unbounded output; memory must not follow.
type lockedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	b.buf.Write(p)
	if b.limit > 0 && b.buf.Len() > b.limit {
		over := b.buf.Len() - b.limit
		rest := b.buf.Bytes()[over:]
		kept := make([]byte, len(rest))
		copy(kept, rest)
		b.buf.Reset()
		b.buf.Write(kept)
		b.truncated = true
	}
	return n, nil
}

func (b *lockedBuffer) snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String(), b.truncated
}
