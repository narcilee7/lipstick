// Package toolsource turns a declared external MCP server into an Environment.
//
// It exists so "add a capability" never means "add a framework concept": a
// browser-use server, a computer-use server, a cloud API server are all just
// ToolSources. The environment package already knows how to bind those into the
// capability registry; this driver only supplies the descriptor.
package toolsource

import (
	"context"
	"fmt"

	"github.com/lipstick-dev/lipstick/environment"
)

// Options configure one MCP-backed environment.
type Options struct {
	Name   string
	Source environment.ToolSource
}

// New builds the environment.
func New(opts Options) environment.Environment {
	if opts.Name == "" {
		opts.Name = opts.Source.Name
	}
	return &env{opts: opts}
}

type env struct{ opts Options }

func (e *env) Info() environment.EnvInfo {
	return environment.EnvInfo{
		Name:    e.opts.Name,
		Kind:    "mcp",
		Version: "1",
	}
}

func (e *env) Placement() environment.PlacementHint {
	if e.opts.Source.Transport == "http" {
		return environment.PlacementHint{Kind: environment.PlacementRemote, Host: e.opts.Source.Endpoint}
	}
	return environment.PlacementHint{Kind: environment.PlacementLocal}
}

func (e *env) Open(ctx context.Context, _ environment.SessionSpec) (environment.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := e.opts.Source.Validate(); err != nil {
		return nil, fmt.Errorf("mcp environment %q: %w", e.opts.Name, err)
	}
	return &session{source: e.opts.Source}, nil
}

func (e *env) Close(context.Context) error { return nil }

type session struct{ source environment.ToolSource }

func (s *session) WorkDir() string { return "" }

func (s *session) ToolSources(context.Context) ([]environment.ToolSource, error) {
	return []environment.ToolSource{s.source}, nil
}

func (s *session) Close(context.Context) error { return nil }

var (
	_ environment.Environment = (*env)(nil)
	_ environment.Session     = (*session)(nil)
)
