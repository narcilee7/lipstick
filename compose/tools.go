package compose

// The tool plane is what gives a run hands: every environment session
// contributes tools to one capability registry, and the MCP ingress serves that
// registry to the harness. Without this wiring the environment package is a
// library the agent never touches.
//
// It is composition only. Environment owns the world, capability owns the
// catalog, gateway/mcp owns the protocol. This file decides their lifecycle for
// one run: open, bind, serve, revoke, close.

import (
	"context"
	"fmt"
	"net"
	"os"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/credential"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/filesystem"
	"github.com/lipstick-dev/lipstick/gateway/mcp"
	"github.com/lipstick-dev/lipstick/redact"
)

type toolPlane struct {
	envs     []environment.Environment
	sessions []environment.Session
	bindings []*environment.Binding
	registry *capability.Registry
	socket   string
	listener net.Listener
	cancel   context.CancelFunc
	names    []string
}

// startToolPlane opens the workspace plus every declared environment, binds all
// their tools into one registry, and starts the MCP ingress.
//
// The listener is bound synchronously: a harness that starts before the socket
// exists reports "MCP server unavailable" and the tools silently never exist,
// which is exactly the failure mode ADR-0010 calls a capability lie.
// planeTransport selects how the tools reach the harness: a local Unix socket
// (stdio bridge) or loopback HTTP (carried to a remote engine by ssh -R).
type planeTransport struct {
	HTTPListener net.Listener
	Token        string
}

func startToolPlane(ctx context.Context, def agent.Definition, workspace, socketPath, version string, secrets credential.Store, red *redact.Redactor, transport planeTransport, guard capability.Guard, extras ...delegateConfig) (*toolPlane, error) {
	built := []environment.Environment{filesystem.New(filesystem.Options{
		Name:       "workspace",
		Root:       workspace,
		ToolPrefix: "ws",
	})}
	declared, err := buildEnvironments(def, secrets, red)
	if err != nil {
		return nil, err
	}
	built = append(built, declared...)

	// Tool names are the harness's addressing scheme: a duplicate prefix would
	// silently shadow one environment's tools with another's.
	prefixes := map[string]bool{"ws": true}
	for _, env := range declared {
		name := env.Info().Name
		if prefixes[name] {
			return nil, fmt.Errorf("environment %q: tool prefix collides with another environment", name)
		}
		prefixes[name] = true
	}

	reg := capability.NewRegistry()
	reg.SetGuard(guard)
	for _, extra := range extras {
		if derr := registerDelegate(reg, extra); derr != nil {
			return nil, derr
		}
	}

	plane := &toolPlane{registry: reg, socket: socketPath}
	fail := func(err error) (*toolPlane, error) {
		_ = plane.closeResources(context.Background())
		return nil, err
	}

	for _, env := range built {
		spec := environment.SessionSpec{ID: "run"}
		if env.Info().Kind == environment.KindFilesystem {
			spec.WorkDir = workspace
		}
		sess, openErr := env.Open(ctx, spec)
		if openErr != nil {
			plane.envs = append(plane.envs, env)
			return fail(fmt.Errorf("environment %s: %w", env.Info().Name, openErr))
		}
		plane.envs = append(plane.envs, env)
		plane.sessions = append(plane.sessions, sess)

		binding, bindErr := environment.BindTools(ctx, sess, reg)
		if bindErr != nil {
			return fail(fmt.Errorf("environment %s: bind tools: %w", env.Info().Name, bindErr))
		}
		plane.bindings = append(plane.bindings, binding)
		plane.names = append(plane.names, binding.Tools()...)
	}

	srv, err := mcp.New(reg, mcp.Identity{Name: "lipstick", Version: version})
	if err != nil {
		return fail(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	plane.cancel = cancel

	if transport.HTTPListener != nil {
		plane.listener = transport.HTTPListener
		plane.socket = "" // nothing to remove
		go func() { _ = srv.ServeHTTP(runCtx, transport.HTTPListener, transport.Token) }()
		return plane, nil
	}

	ln, err := mcp.Listen(socketPath)
	if err != nil {
		return fail(err)
	}
	plane.listener = ln
	go func() {
		// The accept loop ends when the listener closes; a canceled run is a
		// normal shutdown, not an error to surface.
		_ = srv.ServeListener(runCtx, ln)
	}()
	return plane, nil
}

// Close revokes tools, then stops the ingress, then closes the worlds. Order
// matters: the registry must stop advertising a tool before the environment
// behind it goes away.
func (p *toolPlane) Close(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if p.cancel != nil {
		p.cancel()
	}
	if p.listener != nil {
		_ = p.listener.Close()
	}
	return p.closeResources(ctx)
}

func (p *toolPlane) closeResources(ctx context.Context) error {
	var firstErr error
	note := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for i := len(p.bindings) - 1; i >= 0; i-- {
		note(p.bindings[i].Close())
	}
	for i := len(p.sessions) - 1; i >= 0; i-- {
		note(p.sessions[i].Close(ctx))
	}
	for i := len(p.envs) - 1; i >= 0; i-- {
		note(p.envs[i].Close(ctx))
	}
	p.bindings, p.sessions, p.envs = nil, nil, nil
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
