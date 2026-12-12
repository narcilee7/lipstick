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

	var allocCtx context.Context
	var cancelAlloc context.CancelFunc
	if e.opts.CDPURL != "" {
		allocCtx, cancelAlloc = remote.NewAllocator(ctx, e.opts.CDPURL)
	} else {
		execPath := e.opts.ExecPath
		if execPath == "" {
			execPath, err = DetectChrome()
			if err != nil {
				_ = os.RemoveAll(workDir)
				return nil, err
			}
		}
		opts := append(chromedp.DefaultExecAllocatorOptions[:],
			chromedp.Flag("disable-gpu", true),
			chromedp.ExecPath(execPath),
		)
		if e.opts.Visible {
			opts = append(opts, chromedp.VisibleWindow)
		}
		if e.opts.NoSandbox {
			opts = append(opts, chromedp.NoSandbox)
		}
		allocCtx, cancelAlloc = chromedp.NewExecAllocator(ctx, opts...)
	}
	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)

	s := &session{
		env:           e,
		workDir:       workDir,
		browserCtx:    browserCtx,
		cancelAlloc:   cancelAlloc,
		cancelBrowser: cancelBrowser,
	}
	if _, err := chromedp.Run(browserCtx, chromedp.Navigate("about:blank")); err != nil {
		_ = s.Close(context.Background())
		return nil, fmt.Errorf("browser: start session: %w", err)
	}
	return s, nil
}

func (e *env) Close(_ context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = true
	return nil
}

type session struct {
	env           *env
	workDir       string
	browserCtx    context.Context
	cancelAlloc   context.CancelFunc
	cancelBrowser context.CancelFunc

	mu     sync.Mutex
	closed bool
}

func (s *session) WorkDir() string { return s.workDir }

func (s *session) checkOpen() (context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, environment.ErrClosed
	}
	return s.browserCtx, nil
}

func (s *session) ToolSources(ctx context.Context) ([]environment.ToolSource, error) {
	if _, err := s.checkOpen(); err != nil {
		return nil, err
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
	cancelBrowser := s.cancelBrowser
	cancelAlloc := s.cancelAlloc
	workDir := s.workDir
	s.mu.Unlock()

	// Wait for Chrome to shut down cleanly before removing its user-data dir.
	waitErr := chromedp.Cancel(s.browserCtx)
	cancelBrowser()
	cancelAlloc()
	return errors.Join(waitErr, os.RemoveAll(workDir))
}

var _ environment.Environment = (*env)(nil)
var _ environment.Session = (*session)(nil)
