// Package filesystem implements a local workspace environment.
package filesystem

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/internal/process"
)

// Options configures a local filesystem environment.
type Options struct {
	// Name identifies the environment instance; defaults to "workspace".
	Name string
	// Root is the workspace root; defaults to the current directory.
	Root string
	// ReadOnly rejects WriteFile, Remove and the fs_write tool.
	ReadOnly bool
	// IsolateSessions gives each Open call its own subdirectory under Root.
	IsolateSessions bool
	// ToolPrefix namespaces native tool names (e.g. "proj" -> "proj__fs_read")
	// when several environments share one capability registry.
	ToolPrefix string
}

func (e *env) toolName(base string) string {
	if e.opts.ToolPrefix == "" {
		return base
	}
	return e.opts.ToolPrefix + "__" + base
}

// New builds a local filesystem environment.
func New(opts Options) environment.Environment {
	if opts.Name == "" {
		opts.Name = "workspace"
	}
	return &env{opts: opts}
}

type env struct {
	opts Options

	mu     sync.Mutex
	closed bool
}

func (e *env) Info() environment.EnvInfo {
	return environment.EnvInfo{
		Name:    e.opts.Name,
		Kind:    environment.KindFilesystem,
		Version: "1",
		Caps: environment.Capabilities{
			Filesystem: true,
			Shell:      true,
			Persistent: !e.opts.IsolateSessions,
		},
	}
}

func (e *env) Placement() environment.PlacementHint {
	root, err := filepath.Abs(orDefault(e.opts.Root, "."))
	if err != nil {
		return environment.PlacementHint{Kind: environment.PlacementLocal}
	}
	return environment.PlacementHint{Kind: environment.PlacementLocal, WorkDir: root}
}

func (e *env) Open(ctx context.Context, spec environment.SessionSpec) (environment.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, environment.ErrClosed
	}
	root, err := environment.ResolvePath(orDefault(e.opts.Root, "."), ".")
	if err != nil {
		return nil, err
	}
	dir := root
	if spec.WorkDir != "" {
		dir, err = environment.ResolvePath(root, spec.WorkDir)
		if err != nil {
			return nil, err
		}
	} else if e.opts.IsolateSessions {
		if spec.ID == "" {
			return nil, errors.New("filesystem: session ID is required when IsolateSessions is set")
		}
		dir = filepath.Join(root, filepath.FromSlash(strings.ReplaceAll(spec.ID, "/", "-")))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("filesystem: create workspace: %w", err)
	}
	return &session{env: e, root: dir}, nil
}

func (e *env) Close(_ context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = true
	return nil
}

type session struct {
	env *env

	mu     sync.Mutex
	root   string
	closed bool
}

func (s *session) WorkDir() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.root
}

func (s *session) checkOpen() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", environment.ErrClosed
	}
	return s.root, nil
}

func (s *session) resolve(path string) (string, error) {
	root, err := s.checkOpen()
	if err != nil {
		return "", err
	}
	return environment.ResolvePath(root, path)
}

func (s *session) ToolSources(ctx context.Context) ([]environment.ToolSource, error) {
	if _, err := s.checkOpen(); err != nil {
		return nil, err
	}
	return nil, ctx.Err()
}

func (s *session) ReadFile(_ context.Context, path string) ([]byte, error) {
	p, err := s.resolve(path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", environment.ErrNotFound, path)
	}
	return data, err
}

func (s *session) WriteFile(_ context.Context, path string, data []byte, perm fs.FileMode) error {
	if s.env.opts.ReadOnly {
		return fmt.Errorf("%w: workspace is read-only", environment.ErrUnsupported)
	}
	p, err := s.resolve(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, data, perm)
}

func (s *session) Stat(_ context.Context, path string) (fs.FileInfo, error) {
	p, err := s.resolve(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", environment.ErrNotFound, path)
	}
	return info, err
}

func (s *session) ReadDir(_ context.Context, path string) ([]fs.DirEntry, error) {
	p, err := s.resolve(path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", environment.ErrNotFound, path)
	}
	return entries, err
}

func (s *session) Remove(_ context.Context, path string) error {
	if s.env.opts.ReadOnly {
		return fmt.Errorf("%w: workspace is read-only", environment.ErrUnsupported)
	}
	p, err := s.resolve(path)
	if err != nil {
		return err
	}
	if p == s.WorkDir() {
		return errors.New("filesystem: refusing to remove workspace root")
	}
	err = os.RemoveAll(p)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s", environment.ErrNotFound, path)
	}
	return err
}

func (s *session) RunCommand(ctx context.Context, spec environment.CommandSpec) (environment.CommandResult, error) {
	root, err := s.checkOpen()
	if err != nil {
		return environment.CommandResult{}, err
	}
	if spec.Path == "" {
		return environment.CommandResult{}, errors.New("filesystem: command path is required")
	}
	dir := root
	if spec.Dir != "" {
		dir, err = environment.ResolvePath(root, spec.Dir)
		if err != nil {
			return environment.CommandResult{}, err
		}
	}
	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.Timeout)
		defer cancel()
	}
	environ := os.Environ()
	for k, v := range spec.Env {
		environ = append(environ, k+"="+v)
	}
	proc, err := process.Start(process.Spec{
		Path: spec.Path,
		Args: spec.Args,
		Dir:  dir,
		Env:  environ,
	})
	if err != nil {
		return environment.CommandResult{}, err
	}
	if len(spec.Stdin) > 0 {
		if _, err := proc.Stdin().Write(spec.Stdin); err != nil {
			_ = proc.Stdin().Close()
			_ = proc.Terminate(100 * 1000 * 1000)
			return environment.CommandResult{}, err
		}
	}
	_ = proc.Stdin().Close()

	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, _ = io.Copy(&out, proc.Stdout())
		done <- proc.Wait()
	}()

	select {
	case err := <-done:
		res := environment.CommandResult{Stdout: out.Bytes(), Stderr: []byte(proc.StderrTail())}
		if err == nil {
			return res, nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, err
	case <-ctx.Done():
		_ = proc.Terminate(0)
		return environment.CommandResult{}, ctx.Err()
	}
}

func (s *session) Close(_ context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

var _ environment.FileAccess = (*session)(nil)
var _ environment.CommandRunner = (*session)(nil)
var _ environment.ToolRegistrar = (*session)(nil)
