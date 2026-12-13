package compose

// Connectors are environments with an identity: a name, a required secret, and
// an MCP server whose tools are prefixed by that name. The tool plane still
// just opens whatever it is given. This file is the binding contract — declare,
// resolve, inject — plus the guard that makes a connector action nameable by
// the same approval rules as a shell command (ADR-0038).

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/connector"
	"github.com/lipstick-dev/lipstick/credential"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/toolsource"
	"github.com/lipstick-dev/lipstick/host"
	"github.com/lipstick-dev/lipstick/policy"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/redact"
)

// eventPublisher is filled in once the host exists. The tool plane is started
// before the host, but a connector tool cannot be called until a harness is
// up, which is after the publisher is bound.
type eventPublisher struct {
	mu sync.Mutex
	fn func(protocol.Event)
}

func (p *eventPublisher) bind(fn func(protocol.Event)) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.fn = fn
	p.mu.Unlock()
}

func (p *eventPublisher) emit(ev protocol.Event) {
	if p == nil {
		return
	}
	p.mu.Lock()
	fn := p.fn
	p.mu.Unlock()
	if fn != nil {
		fn(ev)
	}
}

// buildConnectors turns connector declarations into MCP environments.
//
// A preset connector is expanded first (connector.Expand), so from here on both
// forms look the same: an MCP environment whose env/headers hold a
// ${secret:…} reference. The secret must already exist. Deleting it is how a
// connector is revoked: the next session refuses to start rather than running
// unsigned. Env and headers are expanded here, so the value reaches the server
// and nowhere that gets written into the definition or the digest.
func buildConnectors(def agent.Definition, secrets credential.Store, red *redact.Redactor) ([]environment.Environment, error) {
	if len(def.Connectors) == 0 {
		return nil, nil
	}
	out := make([]environment.Environment, 0, len(def.Connectors))
	for _, c := range def.Connectors {
		cfg, err := connectorEnvironment(c)
		if err != nil {
			return nil, err
		}
		if secrets == nil {
			return nil, fmt.Errorf("connector %q: secret %q requires a credential store", c.Name, c.Secret)
		}
		// Startup check, not just a formality: it proves the credential exists
		// and, for an OAuth connector, that it can still be refreshed. A
		// connector that fails this refuses to start rather than running
		// unsigned (ADR-0038).
		if _, secretErr := secrets.Get(context.Background(), c.Secret); secretErr != nil {
			return nil, fmt.Errorf("connector %q: %w", c.Name, secretErr)
		}
		// stdio servers get one environment for the life of the process; http
		// servers are asked for headers on every request, so a token that
		// expires mid-session is renewed instead of failing the tool call.
		env, envSecrets, err := credential.ResolveTracked(context.Background(), cfg.Env, secrets)
		if err != nil {
			return nil, fmt.Errorf("connector %q: %w", c.Name, err)
		}
		registerSecrets(red, envSecrets)
		headers, headersFunc, err := mcpHeaders(c.Name, &cfg, secrets, red, connectorRemedy(c))
		if err != nil {
			return nil, fmt.Errorf("connector %q: %w", c.Name, err)
		}
		out = append(out, toolsource.New(toolsource.Options{
			Name:   c.Name,
			Source: mcpSource(c.Name, &cfg, env, headers, headersFunc),
		}))
	}
	return out, nil
}

// connectorRemedy is the command that fixes a credential failure for this
// connector, quoted in errors because "refresh: 400" answers no question.
func connectorRemedy(c agent.Connector) string {
	if c.Type != "" {
		if p, ok := connector.Lookup(c.Type); ok && p.Auth == connector.AuthOAuth {
			return "run `lipstick connectors login " + c.Name + "`"
		}
	}
	return "run `lipstick secrets set " + c.Secret + "`"
}

// mcpHeaders decides how a server gets its HTTP headers.
//
// A request-time resolver is the difference between "the token you signed in
// with" and "the token now": an MCP connection that lives for hours outlives an
// hour-long access token, and reconnecting would throw away the session to fix
// something the credential store already knows how to fix.
func mcpHeaders(name string, cfg *agent.MCPEnvironment, secrets credential.Store, red *redact.Redactor, remedy string) (map[string]string, func(context.Context) (map[string]string, error), error) {
	if len(cfg.Headers) == 0 {
		return nil, nil, nil
	}
	if transport := mcpTransport(cfg); transport != "http" {
		// A spawned process reads its environment once; there is nothing to
		// renew without restarting it.
		headers, secretsFound, err := credential.ResolveTracked(context.Background(), cfg.Headers, secrets)
		if err != nil {
			return nil, nil, err
		}
		registerSecrets(red, secretsFound)
		return headers, nil, nil
	}
	spec := make(map[string]string, len(cfg.Headers))
	for k, v := range cfg.Headers {
		spec[k] = v
	}
	// Register once here, not only inside the resolver: the value exists from
	// the moment the session starts, and anything logged before the first
	// request must already be covered.
	if _, found, err := credential.ResolveTracked(context.Background(), spec, secrets); err != nil {
		return nil, nil, err
	} else {
		registerSecrets(red, found)
	}
	return nil, func(ctx context.Context) (map[string]string, error) {
		headers, secretsFound, err := credential.ResolveTracked(ctx, spec, secrets)
		if err != nil {
			return nil, fmt.Errorf("credential for %s: %w — %s", name, err, remedy)
		}
		// A refreshed token is a new value, and the one it replaces is already
		// in the log of some earlier session: register it as it arrives.
		registerSecrets(red, secretsFound)
		return headers, nil
	}, nil
}

// connectorEnvironment is the launch spec of one connector, whichever way it
// was declared. Expansion is pure: it emits a secret reference, never a value.
func connectorEnvironment(c agent.Connector) (agent.MCPEnvironment, error) {
	if c.Type != "" {
		return connector.Expand(c)
	}
	if c.MCP == nil {
		return agent.MCPEnvironment{}, fmt.Errorf("connector %q: no mcp server declared", c.Name)
	}
	return *c.MCP, nil
}

// registerSecrets teaches the redactor the values this run just handed out.
//
// It happens where the store is read, not at a call site that guesses: this is
// the only moment the plaintext exists in this process.
func registerSecrets(red *redact.Redactor, secrets []credential.Resolved) {
	if red == nil {
		return
	}
	for _, sec := range secrets {
		red.Add(sec.Value, sec.Name)
	}
}

// connectorGuard refuses connector tool calls the policy does not allow.
//
// The title is the tool name (github__create_issue), so an approval_policy
// prefix of "github__" names that system's consequences. Tools that are not
// from a declared connector are left alone: workspace and browser tools keep
// the path they already had.
func connectorGuard(def agent.Definition, broker *host.Broker, pub *eventPublisher, sessionID string) capability.Guard {
	if len(def.Connectors) == 0 {
		return nil
	}
	names := make(map[string]bool, len(def.Connectors))
	for _, c := range def.Connectors {
		names[c.Name] = true
	}
	decide := connectorDecider(def, broker, pub, sessionID)
	var n atomic.Uint64
	return func(ctx context.Context, tool string, _ json.RawMessage) error {
		prefix, _, ok := strings.Cut(tool, "__")
		if !ok || !names[prefix] {
			return nil
		}
		id := fmt.Sprintf("conn-%d", n.Add(1))
		decision := decide(ctx, protocol.ApprovalRequestPayload{
			ApprovalID: id,
			Kind:       protocol.ApprovalToolCall,
			Title:      tool,
		})
		if decisionAllowed(decision) {
			pub.emit(connectorAudit(sessionID, "ok", tool+" "+string(decision)))
			return nil
		}
		if decision == "" {
			decision = protocol.DecisionDeny
		}
		pub.emit(connectorAudit(sessionID, "denied", tool+" "+string(decision)))
		return fmt.Errorf("connector %s: %s refused (%s)", prefix, tool, decision)
	}
}

func connectorDecider(def agent.Definition, broker *host.Broker, pub *eventPublisher, sessionID string) approvalHandler {
	mode, rules := approvalPosture(def)
	engine := policy.New(mode, rules)
	engine.Escalate = func(ctx context.Context, req policy.Request) protocol.ApprovalDecision {
		payload := approvalPayload(req)
		pub.emit(protocol.Event{
			Type:      protocol.EventApprovalRequest,
			SessionID: sessionID,
			Payload:   payload,
		})
		decision := broker.Handler(ctx, payload)
		pub.emit(protocol.Event{
			Type:      protocol.EventApprovalResolved,
			SessionID: sessionID,
			Payload: protocol.ApprovalResolvedPayload{
				ApprovalID: payload.ApprovalID,
				Decision:   decision,
			},
		})
		return decision
	}
	return decideWith(engine)
}

func connectorAudit(sessionID, outcome, detail string) protocol.Event {
	return protocol.Event{
		Type:      protocol.EventAudit,
		SessionID: sessionID,
		Payload: protocol.AuditPayload{
			Kind:    "connector",
			Outcome: outcome,
			Detail:  detail,
		},
	}
}

func decisionAllowed(d protocol.ApprovalDecision) bool {
	switch d {
	case protocol.DecisionAllow, protocol.DecisionAllowOnce, protocol.DecisionAllowSession:
		return true
	default:
		return false
	}
}

// boundConnectorEvent is the session-start record: which systems were signed
// in, and which secret name (never the value) each one uses.
func boundConnectorEvent(sessionID string, c agent.Connector) protocol.Event {
	return protocol.Event{
		Type:      protocol.EventAudit,
		SessionID: sessionID,
		Payload: protocol.AuditPayload{
			Kind:    "connector",
			Outcome: "bound",
			Detail:  c.Name + " secret=" + c.Secret,
		},
	}
}
