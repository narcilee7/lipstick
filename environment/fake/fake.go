// Package fake provides a scriptable in-process environment for tests.
package fake

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"sync"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/filesystem"
)

// Options configures the fake environment.
type Options struct {
	Name         string
	Capabilities environment.Capabilities
	Placement    environment.PlacementHint
	Sources      []environment.ToolSource
	// OpenErr, when set, is returned by Open.
	OpenErr error
	// OnCommand handles RunCommand calls; defaults to running via filesystem.
	OnCommand func(ctx context.Context, spec environment.CommandSpec) (environment.CommandResult, error)
}

// New builds a fake environment backed by a temp workspace.
func New(opts Options) environment.Environment {
	if opts.Name == "" {
		opts.Name = "fake"
	}
	return &env{opts: opts}
}

type env struct {
	opts Options

	mu       sync.Mutex
	closed   bool
	sessions int
}

func (e *env) Info() environment.EnvInfo {
	return environment.EnvInfo{
		Name:    e.opts.Name,
		Kind:    "fake",
		Version: "1",
		Caps:    e.opts.Capabilities,
	}
}

func (e *env) Placement() environment.PlacementHint {
	if e.opts.Placement.Kind == "" {
		return environment.PlacementHint{Kind: environment.PlacementLocal}
	}
	return e.opts.Placement
}

func (e *env) Open(ctx context.Context, spec environment.SessionSpec) (environment.Session, error) {
	if e.opts.OpenErr != nil {
		return nil, e.opts.OpenErr
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, environment.ErrClosed
	}
	root := spec.WorkDir
	if root == "" {
		var err error
		root, err = os.MkdirTemp("", "lipstick-fake-*")
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	e.sessions++
	inner := filesystem.New(filesystem.Options{Root: root})
	fsSession, err := inner.Open(ctx, environment.SessionSpec{})
	if err != nil {
		return nil, err
	}
	files, ok := fsSession.(environment.FileAccess)
	if !ok {
		_ = fsSession.Close(ctx)
		return nil, errors.New("fake: inner session lacks FileAccess")
	}
	runner, ok := fsSession.(environment.CommandRunner)
	if !ok {
		_ = fsSession.Close(ctx)
		return nil, errors.New("fake: inner session lacks CommandRunner")
	}
	return &session{
		env:    e,
		root:   root,
		id:     spec.ID,
		inner:  fsSession,
		files:  files,
		runner: runner,
	}, nil
}

func (e *env) Close(_ context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = true
	return nil
}

type session struct {
	env    *env
	id     string
	inner  environment.Session
	files  environment.FileAccess
	runner environment.CommandRunner

	mu     sync.Mutex
	root   string
	closed bool
}

func (s *session) WorkDir() string { return s.root }

func (s *session) checkOpen() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return environment.ErrClosed
	}
	return nil
}

func (s *session) ToolSources(ctx context.Context) ([]environment.ToolSource, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	out := make([]environment.ToolSource, len(s.env.opts.Sources))
	copy(out, s.env.opts.Sources)
	return out, ctx.Err()
}

func (s *session) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	return s.inner.Close(ctx)
}

func (s *session) ReadFile(ctx context.Context, path string) ([]byte, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	return s.files.ReadFile(ctx, path)
}

func (s *session) WriteFile(ctx context.Context, path string, data []byte, perm fs.FileMode) error {
	if err := s.checkOpen(); err != nil {
		return err
	}
	return s.files.WriteFile(ctx, path, data, perm)
}

func (s *session) Stat(ctx context.Context, path string) (fs.FileInfo, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	return s.files.Stat(ctx, path)
}

func (s *session) ReadDir(ctx context.Context, path string) ([]fs.DirEntry, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	return s.files.ReadDir(ctx, path)
}

func (s *session) Remove(ctx context.Context, path string) error {
	if err := s.checkOpen(); err != nil {
		return err
	}
	return s.files.Remove(ctx, path)
}

func (s *session) RunCommand(ctx context.Context, spec environment.CommandSpec) (environment.CommandResult, error) {
	if err := s.checkOpen(); err != nil {
		return environment.CommandResult{}, err
	}
	if s.env.opts.OnCommand != nil {
		return s.env.opts.OnCommand(ctx, spec)
	}
	return s.runner.RunCommand(ctx, spec)
}

func (s *session) RegisterTools(_ context.Context, _ *capability.Registry) ([]string, error) {
	return nil, nil
}

var _ environment.FileAccess = (*session)(nil)
var _ environment.CommandRunner = (*session)(nil)
