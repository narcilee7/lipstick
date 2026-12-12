// Package browser implements a browser environment backed by Chrome DevTools
// Protocol via chromedp. It can launch a local headless Chrome or attach to
// an existing CDP endpoint (for example a browser running inside a container).
package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"

	"github.com/lipstick-dev/lipstick/environment"
)

// Options configures a browser environment.
type Options struct {
	Name string
	// CDPURL attaches to a running browser's DevTools websocket/HTTP endpoint.
	// When empty, a local Chrome process is launched.
	CDPURL string
	// ExecPath is the Chrome/Chromium binary path; empty uses chromedp's
	// default lookup.
	ExecPath string
	// Visible shows the browser window; the default is headless.
	Visible bool
	// NoSandbox disables Chrome's internal sandbox (needed inside some
	// unprivileged containers; prefer lipstick's host sandbox when possible).
	NoSandbox bool
	// ToolPrefix namespaces native tool names (e.g. "web__browser_navigate").
	ToolPrefix string
}

// New builds a browser environment.
func New(opts Options) environment.Environment {
	if opts.Name == "" {
		opts.Name = "browser"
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
		Kind:    environment.KindBrowser,
		Version: "1",
		Caps: environment.Capabilities{
			Browser: true,
		},
	}
}

func (e *env) Placement() environment.PlacementHint {
	return environment.PlacementHint{Kind: environment.PlacementLocal}
}

func (e *env) Open(ctx context.Context, _ environment.SessionSpec) (environment.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, environment.ErrClosed
	}
	e.mu.Unlock()

	workDir, err := os.MkdirTemp("", "lipstick-browser-*")
	if err != nil {
		return nil, fmt.Errorf("browser: create session dir: %w", err)
	}
	// The browser is started on first use, not on Open: a session that only
	// talks to the filesystem must not pay for (or fail because of) Chrome,
	// and the tool set is registered before any page exists.
	return &session{env: e, workDir: workDir}, nil
}

func (e *env) Close(_ context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = true
	return nil
}

type session struct {
	env     *env
	workDir string

	mu            sync.Mutex
	closed        bool
	started       bool
	startErr      error
	browserCtx    context.Context
	cancelAlloc   context.CancelFunc
	cancelBrowser context.CancelFunc
}

// ensureStarted launches (or attaches to) Chrome and opens a blank page. It
// runs once; a failure is cached so repeated tool calls do not retry a broken
// browser on every invocation.
func (s *session) ensureStarted(ctx context.Context) (context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, environment.ErrClosed
	}
	if s.started {
		return s.browserCtx, nil
	}
	if s.startErr != nil {
		return nil, s.startErr
	}

	var allocCtx context.Context
	var cancelAlloc context.CancelFunc
	if s.env.opts.CDPURL != "" {
		allocCtx, cancelAlloc = remote.NewAllocator(ctx, s.env.opts.CDPURL)
	} else {
		execPath := s.env.opts.ExecPath
		if execPath == "" {
			execPath, s.startErr = DetectChrome()
			if s.startErr != nil {
				return nil, s.startErr
			}
		}
		opts := append(chromedp.DefaultExecAllocatorOptions[:],
			chromedp.Flag("disable-gpu", true),
			chromedp.ExecPath(execPath),
		)
		if s.env.opts.Visible {
			opts = append(opts, chromedp.VisibleWindow)
		}
		if s.env.opts.NoSandbox {
			opts = append(opts, chromedp.NoSandbox)
		}
		allocCtx, cancelAlloc = chromedp.NewExecAllocator(ctx, opts...)
	}
	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)
	if _, err := chromedp.Run(browserCtx, chromedp.Navigate("about:blank")); err != nil {
		cancelBrowser()
		cancelAlloc()
		s.startErr = fmt.Errorf("browser: start: %w", err)
		return nil, s.startErr
	}
	s.browserCtx = browserCtx
	s.cancelAlloc = cancelAlloc
	s.cancelBrowser = cancelBrowser
	s.started = true
	return browserCtx, nil
}

func (s *session) WorkDir() string { return s.workDir }

// checkOpen returns the browser context, starting Chrome if this is the first
// use. Handlers translate the error into an in-band tool failure.
func (s *session) checkOpen(ctx context.Context) (context.Context, error) {
	return s.ensureStarted(ctx)
}

func (s *session) ToolSources(ctx context.Context) ([]environment.ToolSource, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, environment.ErrClosed
	}
	return nil, ctx.Err()
}

func (s *session) Close(_ context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	browserCtx := s.browserCtx
	cancelBrowser := s.cancelBrowser
	cancelAlloc := s.cancelAlloc
	started := s.started
	workDir := s.workDir
	s.mu.Unlock()

	var waitErr error
	if started {
		// Wait for Chrome to shut down cleanly before removing its data dir.
		waitErr = chromedp.Cancel(browserCtx)
	}
	if cancelBrowser != nil {
		cancelBrowser()
	}
	if cancelAlloc != nil {
		cancelAlloc()
	}
	return errors.Join(waitErr, os.RemoveAll(workDir))
}

var _ environment.Environment = (*env)(nil)
var _ environment.Session = (*session)(nil)
