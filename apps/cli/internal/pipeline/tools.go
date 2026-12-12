package pipeline

// The tool plane is what gives a run hands: an environment session contributes
// tools to the capability registry, and the MCP ingress serves that registry to
// the harness. Without this wiring the environment package is a library the
// agent never touches.
//
// It is composition only. Each piece keeps its own contract: environment owns
// the world, capability owns the catalog, gateway/mcp owns the protocol. This
// file decides their lifecycle for one run.

import (
	"context"
	"net"
	"os"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/filesystem"
	"github.com/lipstick-dev/lipstick/gateway/mcp"
)

type toolPlane struct {
	env      environment.Environment
	session  environment.Session
	binding  *environment.Binding
	registry *capability.Registry
	socket   string
	listener net.Listener
	cancel   context.CancelFunc
	names    []string
}

// startToolPlane opens the session's environment, binds its tools, and starts
// the MCP ingress on socketPath.
//
// The listener is bound synchronously: a harness that starts before the socket
// exists reports "MCP server unavailable" and the tools silently never exist,
// which is exactly the failure mode ADR-0010 calls a capability lie.
func startToolPlane(ctx context.Context, workspace, socketPath, version string, extras ...delegateConfig) (*toolPlane, error) {
	env := filesystem.New(filesystem.Options{
		Name:       "workspace",
		Root:       workspace,
		ToolPrefix: "ws",
	})
	session, err := env.Open(ctx, environment.SessionSpec{ID: "run", WorkDir: workspace})
	if err != nil {
		_ = env.Close(ctx)
		return nil, err
	}

	reg := capability.NewRegistry()
	for _, extra := range extras {
		if derr := registerDelegate(reg, extra); derr != nil {
			_ = session.Close(ctx)
			_ = env.Close(ctx)
			return nil, derr
		}
	}
	binding, err := environment.BindTools(ctx, session, reg)
	if err != nil {
		_ = session.Close(ctx)
		_ = env.Close(ctx)
		return nil, err
	}

	ln, err := mcp.Listen(socketPath)
	if err != nil {
		_ = binding.Close()
		_ = session.Close(ctx)
		_ = env.Close(ctx)
		return nil, err
	}
	srv, err := mcp.New(reg, mcp.Identity{Name: "lipstick", Version: version})
	if err != nil {
		_ = ln.Close()
		_ = binding.Close()
		_ = session.Close(ctx)
		_ = env.Close(ctx)
		return nil, err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	go func() {
		// The accept loop ends when the listener closes; a canceled run is a
		// normal shutdown, not an error to surface.
		_ = srv.ServeListener(runCtx, ln)
	}()

	return &toolPlane{
		env:      env,
		session:  session,
		binding:  binding,
		registry: reg,
		socket:   socketPath,
		listener: ln,
		cancel:   cancel,
		names:    binding.Tools(),
	}, nil
}

// Close revokes the session's tools, then stops the ingress. Order matters:
// the registry must stop advertising a tool before the environment behind it
// goes away, or a harness can call into a closed world.
func (p *toolPlane) Close(ctx context.Context) error {
	if p == nil {
		return nil
	}
	p.cancel()
	if p.listener != nil {
		_ = p.listener.Close()
	}
	var firstErr error
	if p.binding != nil {
		if err := p.binding.Close(); err != nil {
			firstErr = err
		}
	}
	if p.session != nil {
		if err := p.session.Close(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if p.env != nil {
		if err := p.env.Close(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if p.socket != "" {
		_ = os.Remove(p.socket)
	}
	return firstErr
}

// Names lists the tools this plane exposed, for the run summary and tests.
func (p *toolPlane) Names() []string {
	if p == nil {
		return nil
	}
	return append([]string(nil), p.names...)
}
