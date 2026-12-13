package environment

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/capability/mcpclient"
)

// Binding connects one environment session's tools to a capability registry:
// native tools via ToolRegistrar, plus any external MCP ToolSources.
type Binding struct {
	registry *capability.Registry
	native   []string
	bridges  []*mcpclient.Bridge

	mu     sync.Mutex
	closed bool
}

// BindTools registers the session's native tools and connects its external
// tool sources. If any step fails, already-connected tools are rolled back.
func BindTools(ctx context.Context, session Session, reg *capability.Registry) (*Binding, error) {
	if session == nil {
		return nil, errors.New("environment: session is required")
	}
	if reg == nil {
		return nil, errors.New("environment: registry is required")
	}
	b := &Binding{registry: reg}
	if err := b.bind(ctx, session); err != nil {
		_ = b.Close()
		return nil, err
	}
	return b, nil
}

func (b *Binding) bind(ctx context.Context, session Session) error {
	if registrar, ok := session.(ToolRegistrar); ok {
		names, err := registrar.RegisterTools(ctx, b.registry)
		if err != nil {
			return fmt.Errorf("environment: register native tools: %w", err)
		}
		b.native = names
	}
	sources, err := session.ToolSources(ctx)
	if err != nil {
		return fmt.Errorf("environment: tool sources: %w", err)
	}
	for _, src := range sources {
		if err := src.Validate(); err != nil {
			return err
		}
		bridge, err := mcpclient.Connect(ctx, b.registry, mcpclient.ServerConfig{
			Name:      src.Name,
			Transport: src.Transport,
			Command:   src.Command,
			WorkDir:   src.WorkDir,
			Env:       src.Env,
			Endpoint:  src.Endpoint,
			Headers:   src.Headers,
			// Per-request resolution: an OAuth token that expires mid-session is
			// refreshed by the credential store, not by reconnecting.
			HeadersFunc: src.HeadersFunc,
		})
		if err != nil {
			return fmt.Errorf("environment: connect tool source %q: %w", src.Name, err)
		}
		b.bridges = append(b.bridges, bridge)
	}
	return nil
}

// Tools returns every tool name this binding added to the registry.
func (b *Binding) Tools() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(b.native))
	out = append(out, b.native...)
	for _, br := range b.bridges {
		out = append(out, br.Tools()...)
	}
	return out
}

// Close revokes only this binding's tools and disconnects its bridges.
func (b *Binding) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	bridges := b.bridges
	b.bridges = nil
	native := b.native
	b.native = nil
	b.mu.Unlock()

	for _, name := range native {
		b.registry.Unregister(name)
	}
	var errs []error
	for _, br := range bridges {
		if err := br.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
