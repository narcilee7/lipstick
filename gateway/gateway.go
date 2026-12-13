// Package gateway is lipstick's single external face: every message in, every
// notification and approval out, and the governance that sits between them.
//
// The gateway owns no transport. Adapters implement channel.Channel and
// translate platform formats; the gateway normalizes, authorizes, routes and
// degrades. It talks to the host through two narrow ports — Sink for inbound
// turns, Approver for approval decisions — so the host never learns which
// platform a message came from.
//
// Design rules enforced here:
//
//   - Routing is deterministic: a conversation place maps to one session key
//     derived from (agent instance, channel, surface).
//   - Capability gaps degrade, never fail: a channel that cannot push gets a
//     queue, a channel that cannot render buttons gets a reply grammar.
//   - Approvals always have a deadline. Silence auto-declines.
//   - Every decision is audited through the edge auditor.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/gateway/edge"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/redact"
	"github.com/lipstick-dev/lipstick/storage"
)

// DefaultApprovalTimeout is how long an approval may sit unanswered before the
// gateway auto-declines it.
const DefaultApprovalTimeout = 10 * time.Minute

// Errors the gateway reports.
var (
	ErrDuplicateChannel = errors.New("gateway: channel already registered")
	ErrNoChannel        = errors.New("gateway: channel not registered")
)

// Sink is the host side of inbound traffic: it accepts a turn for a session.
// The gateway does not know whether that starts a run, queues behind one, or
// steers an active one — that is the supervisor's business.
type Sink interface {
	Accept(ctx context.Context, sessionID string, in protocol.Input) error
}

// SinkFunc adapts a function to Sink.
type SinkFunc func(ctx context.Context, sessionID string, in protocol.Input) error

// Accept implements Sink.
func (f SinkFunc) Accept(ctx context.Context, sessionID string, in protocol.Input) error {
	return f(ctx, sessionID, in)
}

// Approver is the host side of approval decisions.
type Approver interface {
	Resolve(ctx context.Context, sessionID, approvalID string, decision protocol.ApprovalDecision, reason string) error
}

// ApproverFunc adapts a function to Approver.
type ApproverFunc func(ctx context.Context, sessionID, approvalID string, decision protocol.ApprovalDecision, reason string) error

// Resolve implements Approver.
func (f ApproverFunc) Resolve(ctx context.Context, sessionID, approvalID string, decision protocol.ApprovalDecision, reason string) error {
	return f(ctx, sessionID, approvalID, decision, reason)
}

// OwnerAddress is where owner-facing notices (pairing requests) are delivered.
type OwnerAddress struct {
	Identity channel.Identity
	Surface  channel.Surface
}

// Config is the gateway's dependencies. AgentInstanceID, Registry and Sink are
// required.
type Config struct {
	// AgentInstanceID is the instance whose conversations this gateway
	// serves; it is the first segment of every session key.
	AgentInstanceID string
	// Registry is the address book (routes, principals, bindings).
	Registry storage.Store
	// Sink carries inbound turns to the host.
	Sink Sink
	// Approver receives approval decisions. Nil means decisions are not
	// forwarded (the run will time out host-side).
	Approver Approver
	// Guard authenticates and authorizes identities. Nil trusts whatever the
	// adapter reports — acceptable only for local terminal runs.
	Guard *edge.Guard
	// Auditor records governance decisions and traffic. When nil and Events
	// is set, an event-log auditor is installed.
	Auditor edge.Auditor
	// Events is the durable event log.
	Events storage.EventLog
	// Redactor removes known secret values from audit entries before they are
	// persisted. Nil means audit detail is stored as-is.
	Redactor *redact.Redactor
	// Outbox holds messages for channels that cannot push. Nil installs a
	// MemoryOutbox.
	Outbox Outbox
	// Router replaces the default router.
	Router *Router
	// Models decides which model a new session runs on, per conversation
	// place. Nil means every session uses the harness default. This only
	// records a preference; lipstick never proxies model traffic.
	Models ModelResolver
	// Owner is shown pairing requests the gateway sends on the owner's
	// behalf, when the guard needs it.
	Owner *OwnerAddress
	// ApprovalTimeout overrides DefaultApprovalTimeout. Zero uses the
	// default.
	ApprovalTimeout time.Duration
	// Now is injectable time. Default time.Now.
	Now func() time.Time
	// Memory is the owner's control of long-term memory. Nil leaves the
	// memory commands unrecognized, so they fall through to the agent.
	Memory Memory
	// Phase reports a live session as "working" or "idle". Nil means idle.
	// A session with a pending approval is "blocked" regardless.
	Phase func(sessionID string) string
	// Handoff delivers a note to another named instance. Nil leaves the
	// command unrecognized.
	Handoff func(ctx context.Context, name, note string) error
}

// Service is the gateway. Register every channel, then Serve.
type Service struct {
	cfg      Config
	router   *Router
	approval time.Duration

	mu       sync.RWMutex
	channels map[string]channel.Channel

	approvals *approvalBook
}

// New builds a gateway service.
func New(cfg Config) (*Service, error) {
	if cfg.AgentInstanceID == "" {
		return nil, errors.New("gateway: AgentInstanceID is required")
	}
	if cfg.Registry == nil {
		return nil, errors.New("gateway: Registry is required")
	}
	if cfg.Sink == nil {
		return nil, errors.New("gateway: Sink is required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Outbox == nil {
		cfg.Outbox = NewMemoryOutbox(0)
	}
	if cfg.Auditor == nil && cfg.Events != nil {
		cfg.Auditor = edge.NewEventLogAuditor(cfg.Events, "gateway", edge.WithRedactor(cfg.Redactor))
	}
	if cfg.Router == nil {
		cfg.Router = NewRouter(cfg.Registry, WithClock(cfg.Now), WithModelResolver(cfg.Models))
	}
	timeout := cfg.ApprovalTimeout
	if timeout == 0 {
		timeout = DefaultApprovalTimeout
	}
	s := &Service{
		cfg:       cfg,
		router:    cfg.Router,
		approval:  timeout,
		channels:  make(map[string]channel.Channel),
		approvals: newApprovalBook(cfg.Now),
	}
	s.approvals.onAuto = func(ctx context.Context, p *pendingApproval) {
		s.resolveApproval(ctx, p, protocol.DecisionDeny, "timeout")
	}
	return s, nil
}

// Register adds a channel adapter. Adapter names must be unique.
func (s *Service) Register(ch channel.Channel) error {
	info := ch.Info()
	if info.Name == "" {
		return errors.New("gateway: channel has no name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.channels[info.Name]; ok {
		return fmt.Errorf("%w: %s", ErrDuplicateChannel, info.Name)
	}
	s.channels[info.Name] = ch
	return nil
}

// Channels lists registered adapter names.
func (s *Service) Channels() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.channels))
	for name := range s.channels {
		out = append(out, name)
	}
	return out
}

// Serve runs every registered channel's inbound loop until ctx is canceled or
// any loop fails.
func (s *Service) Serve(ctx context.Context) error {
	s.mu.RLock()
	chans := make([]channel.Channel, 0, len(s.channels))
	for _, ch := range s.channels {
		chans = append(chans, ch)
	}
	s.mu.RUnlock()
	if len(chans) == 0 {
		return errors.New("gateway: no channels registered")
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	errCh := make(chan error, len(chans))
	var wg sync.WaitGroup
	for _, ch := range chans {
		wg.Add(1)
		go func(ch channel.Channel) {
			defer wg.Done()
			if err := ch.Run(ctx, channel.InboundHandlerFunc(s.HandleInbound)); err != nil && !errors.Is(err, context.Canceled) {
				errCh <- fmt.Errorf("channel %s: %w", ch.Info().Name, err)
			}
		}(ch)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()

	select {
	case <-ctx.Done():
		<-done
		return ctx.Err()
	case err := <-errCh:
		cancel()
		<-done
		return err
	case <-done:
		return nil
	}
}

// HandleInbound is the whole inbound path: authenticate, authorize, resolve the
// session, flush anything held for this conversation, hand the turn to the
// host. Adapters call it; tests call it directly.
func (s *Service) HandleInbound(ctx context.Context, in channel.Inbound) error {
	s.audit(ctx, edge.AuditEntry{
		Kind:    edge.KindInbound,
		Channel: in.Channel,
		Surface: in.Surface.String(),
		Outcome: "ok",
		Detail:  truncate(in.Text(), 200),
	})

	principal, err := s.authenticate(ctx, in)
	if err != nil {
		return s.rejectInbound(ctx, in, err)
	}

	// Owner commands (pairing approval) are governance, not conversation.
	if handled, herr := s.handleOwnerCommand(ctx, in, principal); handled {
		return herr
	}

	route, created, err := s.router.Resolve(ctx, s.cfg.AgentInstanceID, in)
	if err != nil {
		return err
	}
	if created {
		s.audit(ctx, edge.AuditEntry{
			Kind: edge.KindAuthz, Principal: principal.ID, Channel: in.Channel,
			Surface: in.Surface.String(), Outcome: "session_created", Detail: route.SessionID,
		})
	}

	// The user is here: deliver what the channel could not push.
	if err := s.flushOutbox(ctx, route); err != nil {
		return err
	}

	if in.Interaction != nil {
		return s.handleInteraction(ctx, in, route)
	}

	// Text-only approval grammar, checked before the text reaches the agent.
	if action, ref, ok := ParseDecisionText(in.Text()); ok {
		if s.applyDecision(ctx, route, ref, action, "typed reply") {
			return nil
		}
	}

	return s.cfg.Sink.Accept(ctx, route.SessionID, protocol.Input{
		Messages: []protocol.Message{{
			Role:    "user",
			Content: in.Blocks,
		}},
	})
}

// authenticate runs the edge guard, or trusts the adapter when no guard is
// configured (local terminal runs).
func (s *Service) authenticate(ctx context.Context, in channel.Inbound) (edge.Principal, error) {
	if s.cfg.Guard == nil {
		return edge.Principal{ID: "local", DisplayName: in.From.User}, nil
	}
	return s.cfg.Guard.Authenticate(ctx, in.Channel, in.From.User)
}

// rejectInbound turns an authentication failure into a user-facing reply, so a
// stranger learns they need pairing instead of experiencing silence.
func (s *Service) rejectInbound(ctx context.Context, in channel.Inbound, err error) error {
	addr := addressOfInbound(s.cfg.AgentInstanceID, in)
	switch {
	case errors.Is(err, edge.ErrPairingRequired):
		var pre *edge.PairingRequiredError
		msg := "This agent requires pairing. Ask the owner to approve."
		if errors.As(err, &pre) && pre.Code != "" {
			msg = fmt.Sprintf("This agent requires pairing (code %s).", pre.Code)
		}
		_, _ = s.sendTo(ctx, addr, textOutbound(addr, msg))
		s.audit(ctx, edge.AuditEntry{Kind: edge.KindAuthn, Channel: in.Channel, Surface: in.Surface.String(), Outcome: "pairing_required"})
		return nil
	case errors.Is(err, edge.ErrForbidden):
		_, _ = s.sendTo(ctx, addr, textOutbound(addr, "Not authorized."))
		s.audit(ctx, edge.AuditEntry{Kind: edge.KindAuthz, Channel: in.Channel, Surface: in.Surface.String(), Outcome: "denied", Detail: err.Error()})
		return nil
	default:
		return err
	}
}

// handleOwnerCommand processes "pair <code>" / "deny <code>" from a text-only
// owner channel.
func (s *Service) handleOwnerCommand(ctx context.Context, in channel.Inbound, _ edge.Principal) (bool, error) {
	if handled, merr := s.handleMemoryCommand(ctx, in); handled {
		return true, merr
	}
	if handled, serr := s.handleStatusCommand(ctx, in); handled {
		return true, serr
	}
	if s.cfg.Guard == nil {
		return false, nil
	}
	verb, code, ok := edge.ParsePairingCommand(in.Text())
	if !ok {
		return false, nil
	}
	addr := addressOfInbound(s.cfg.AgentInstanceID, in)
	reply := func(msg string) { _, _ = s.sendTo(ctx, addr, textOutbound(addr, msg)) }

	switch verb {
	case "pair":
		binding, err := s.cfg.Guard.ApprovePairing(ctx, code)
		if err != nil {
			// The owner is told what went wrong; the message was consumed,
			// so this is not an error to propagate.
			reply("Pairing failed: " + err.Error())
			return true, nil //nolint:nilerr // failure is reported to the user
		}
		reply(fmt.Sprintf("Paired %s:%s.", binding.Channel, binding.UserID))
		return true, nil
	case "deny":
		if err := s.cfg.Guard.DenyPairing(ctx, code); err != nil {
			reply("Deny failed: " + err.Error())
			return true, nil //nolint:nilerr // failure is reported to the user
		}
		reply("Pairing request denied.")
		return true, nil
	}
	return false, nil
}

// handleInteraction resolves a button press: an approval decision, or a pairing
// decision from the owner's DM.
func (s *Service) handleInteraction(ctx context.Context, in channel.Inbound, route storage.RouteRecord) error {
	inter := in.Interaction
	addr := addressOfInbound(s.cfg.AgentInstanceID, in)

	switch inter.Action {
	case ActionPairingApprove, ActionPairingDeny:
		if s.cfg.Guard != nil {
			if inter.Action == ActionPairingApprove {
				if _, err := s.cfg.Guard.ApprovePairing(ctx, inter.Ref); err != nil {
					_, _ = s.sendTo(ctx, addr, textOutbound(addr, "Pairing failed."))
				} else {
					_, _ = s.sendTo(ctx, addr, textOutbound(addr, "Paired."))
				}
			} else {
				_ = s.cfg.Guard.DenyPairing(ctx, inter.Ref)
				_, _ = s.sendTo(ctx, addr, textOutbound(addr, "Pairing request denied."))
			}
		}
		return s.ack(ctx, in)
	case ActionApprovalAllow, ActionApprovalAllowOnce, ActionApprovalAllowSession,
		ActionApprovalDeny, ActionApprovalCancel:
		if !s.applyDecision(ctx, route, inter.Ref, inter.Action, "interaction") {
			// Expired or unknown: tell the user instead of a silent spinner.
			_, _ = s.sendTo(ctx, addr, textOutbound(addr, "That request is no longer open."))
		}
		return s.ack(ctx, in)
	default:
		s.audit(ctx, edge.AuditEntry{Kind: edge.KindInbound, Channel: in.Channel, Surface: in.Surface.String(), Outcome: "unknown_action", Detail: inter.Action})
		return s.ack(ctx, in)
	}
}

// applyDecision resolves a pending approval. It reports whether the decision
// referred to something pending in this session.
func (s *Service) applyDecision(ctx context.Context, route storage.RouteRecord, approvalID, action, reason string) bool {
	p, ok := s.approvals.get(approvalID)
	if !ok || p.sessionID != route.SessionID {
		return false
	}
	decision, ok := DecisionFor(action)
	if !ok {
		return false
	}
	s.approvals.remove(approvalID)
	s.resolveApproval(ctx, p, decision, reason)
	return true
}

// resolveApproval applies a decision host-side and closes the loop in the
// conversation, editing the original prompt when the adapter can.
func (s *Service) resolveApproval(ctx context.Context, p *pendingApproval, decision protocol.ApprovalDecision, reason string) {
	if s.cfg.Approver != nil {
		_ = s.cfg.Approver.Resolve(ctx, p.sessionID, p.approvalID, decision, reason)
	}
	out := textOutbound(p.addr, resolutionText(p.approvalID, decision, reason))
	out.UpdateRef = p.messageRef
	if _, err := s.sendTo(ctx, p.addr, out); err != nil {
		// The decision already reached the host; failing to render it is a
		// channel problem, not a reason to unwind.
		s.audit(ctx, edge.AuditEntry{Kind: edge.KindOutbound, Channel: p.addr.channel, Surface: p.addr.surface.String(), Outcome: "error", Detail: err.Error()})
	}
	s.audit(ctx, edge.AuditEntry{
		Kind: edge.KindAuthz, Channel: p.addr.channel, Surface: p.addr.surface.String(),
		Outcome: string(decision), Detail: p.approvalID,
	})
}

// DispatchEvent routes one session event out to the conversation it belongs to.
// Ephemeral streaming events (text deltas, progress) are never routed here:
// they belong to the HTTP/SSE face, which is allowed to drop them.
func (s *Service) DispatchEvent(ctx context.Context, sessionID string, ev protocol.Event) error {
	render, ok := notificationFor(ev)
	if !ok {
		return nil
	}
	route, err := s.router.Address(ctx, sessionID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			// A CLI-only session has no conversation to notify.
			return nil
		}
		return err
	}
	ch, err := s.channelFor(route.Channel)
	if err != nil {
		return err
	}
	addr := addressOfRoute(route)
	out := render(ch.Info().Caps)

	// A resolved approval cancels the pending timer: the host decided first.
	if p, isPayload := ev.Payload.(protocol.ApprovalResolvedPayload); isPayload {
		s.approvals.remove(p.ApprovalID)
	}

	d, err := s.sendTo(ctx, addr, out)
	if err != nil {
		return err
	}
	if req, isReq := ev.Payload.(protocol.ApprovalRequestPayload); isReq {
		s.approvals.put(&pendingApproval{
			approvalID: req.ApprovalID,
			sessionID:  sessionID,
			addr:       addr,
			deadline:   s.cfg.Now().Add(s.approval),
			messageRef: d.MessageID,
		})
	}
	return nil
}

// SweepApprovals auto-declines approvals whose deadline passed. The host
// scheduler calls it on a tick; tests call it directly.
func (s *Service) SweepApprovals(ctx context.Context) int {
	return s.approvals.Sweep(ctx)
}

// NotifyPrincipal pushes text to every handle bound to a principal.
//
// Background work uses this to speak first: there is no inbound turn to
// answer. Each handle is addressed as a DM (a terminal binding stays a
// terminal surface). A channel that cannot push queues the message; one
// that can is delivered immediately. An unknown principal is silence, not
// an error — there is simply no one to tell.
func (s *Service) NotifyPrincipal(ctx context.Context, principalID, text string) error {
	text = strings.TrimSpace(text)
	if s == nil || principalID == "" || text == "" {
		return nil
	}
	ids, err := s.cfg.Registry.Identities().ListByIdentity(ctx, principalID)
	if err != nil {
		return err
	}
	var first error
	for _, id := range ids {
		surface := channel.Surface{Kind: channel.SurfaceDM, ID: id.UserID}
		if id.Channel == channel.NameTerminal {
			surface.Kind = channel.SurfaceTerminal
		}
		addr := routeAddress{
			sessionKey: SessionKey(s.cfg.AgentInstanceID, id.Channel, surface),
			channel:    id.Channel,
			user:       id.UserID,
			surface:    surface,
		}
		if _, err := s.sendTo(ctx, addr, textOutbound(addr, text)); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// PendingApprovals reports how many approvals await a human.
func (s *Service) PendingApprovals() int { return s.approvals.len() }

// sendTo delivers through the adapter, falling back to the outbox when the
// channel cannot push. This is the single place capability degradation is
// decided for outbound traffic.
func (s *Service) sendTo(ctx context.Context, addr routeAddress, out channel.Outbound) (channel.Delivery, error) {
	ch, err := s.channelFor(addr.channel)
	if err != nil {
		return channel.Delivery{}, err
	}
	out.To = channel.Identity{Channel: addr.channel, User: addr.user}
	out.Surface = addr.surface

	if !ch.Info().Caps.AllowsOutbound() {
		dropped, qerr := s.cfg.Outbox.Enqueue(ctx, addr.sessionKey, out)
		if qerr != nil {
			return channel.Delivery{}, qerr
		}
		s.audit(ctx, edge.AuditEntry{
			Kind: edge.KindOutbound, Channel: addr.channel, Surface: addr.surface.String(),
			Outcome: "queued", Detail: fmt.Sprintf("dropped %d", dropped),
		})
		return channel.Delivery{Mode: channel.Queued, QueuedReason: "channel cannot push"}, nil
	}

	d, err := ch.Send(ctx, out)
	if err != nil {
		return channel.Delivery{}, err
	}
	s.audit(ctx, edge.AuditEntry{
		Kind: edge.KindOutbound, Channel: addr.channel, Surface: addr.surface.String(),
		Outcome: string(d.Mode), Detail: truncate(out.Text(), 200),
	})
	return d, nil
}

// flushOutbox delivers everything held for a conversation, oldest first,
// re-queueing the remainder if an adapter fails mid-flush.
func (s *Service) flushOutbox(ctx context.Context, route storage.RouteRecord) error {
	queued, err := s.cfg.Outbox.Drain(ctx, route.SessionKey)
	if err != nil {
		return err
	}
	ch, err := s.channelFor(route.Channel)
	if err != nil {
		return err
	}
	for i, out := range queued {
		if _, err := ch.Send(ctx, out); err != nil {
			for _, rest := range queued[i:] {
				_, _ = s.cfg.Outbox.Enqueue(ctx, route.SessionKey, rest)
			}
			return err
		}
		s.audit(ctx, edge.AuditEntry{Kind: edge.KindOutbound, Channel: route.Channel, Surface: route.SurfaceID, Outcome: "flushed"})
	}
	return nil
}

// ack answers a UI callback so the platform stops spinning the button.
func (s *Service) ack(ctx context.Context, in channel.Inbound) error {
	ch, err := s.channelFor(in.Channel)
	if err != nil {
		return err
	}
	if err := ch.AckInteraction(ctx, channel.InteractionAck{
		Token:  in.Interaction.Token,
		Action: in.Interaction.Action,
	}); err != nil {
		// Ping FEISHU/Telegram deadlines are soft: an expired token means the
		// button was already answered elsewhere.
		s.audit(ctx, edge.AuditEntry{Kind: edge.KindOutbound, Channel: in.Channel, Surface: in.Surface.String(), Outcome: "ack_failed", Detail: err.Error()})
	}
	return nil
}

func (s *Service) channelFor(name string) (channel.Channel, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ch, ok := s.channels[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoChannel, name)
	}
	return ch, nil
}

func (s *Service) audit(ctx context.Context, e edge.AuditEntry) {
	if s.cfg.Auditor == nil {
		return
	}
	s.cfg.Auditor.Record(ctx, e)
}

// notificationFor maps an event to an outbound renderer. ok is false for
// events that belong on the streaming face rather than in a conversation.
func notificationFor(ev protocol.Event) (func(channel.Capabilities) channel.Outbound, bool) {
	switch ev.Type {
	case protocol.EventApprovalRequest:
		p, isPayload := ev.Payload.(protocol.ApprovalRequestPayload)
		if !isPayload {
			return nil, false
		}
		return func(caps channel.Capabilities) channel.Outbound { return approvalPrompt(p, caps) }, true
	case protocol.EventApprovalResolved:
		p, isPayload := ev.Payload.(protocol.ApprovalResolvedPayload)
		if !isPayload {
			return nil, false
		}
		return func(channel.Capabilities) channel.Outbound {
			return textOutboundFor(resolutionText(p.ApprovalID, p.Decision, p.Reason))
		}, true
	case protocol.EventAgentMessage:
		// The answer itself, not just "a turn happened". A daemon whose user
		// is on a phone must receive what the agent said; the durable event is
		// already the exact text the terminal/transcript shows.
		//
		// PayloadAs, not a type assertion: replay decodes pointers and the host
		// publishes `*AgentMessagePayload`, so both shapes must resolve.
		p, isPayload := protocol.PayloadAs[protocol.AgentMessagePayload](ev)
		if !isPayload || strings.TrimSpace(p.Text) == "" {
			return nil, false
		}
		return func(channel.Capabilities) channel.Outbound { return textOutboundFor(p.Text) }, true
	case protocol.EventTurnCompleted:
		return func(channel.Capabilities) channel.Outbound { return textOutboundFor("Turn complete.") }, true
	case protocol.EventError:
		msg := "Run failed."
		if p, isPayload := ev.Payload.(protocol.ErrorPayload); isPayload {
			msg = "Run failed: " + p.Message
		}
		return func(channel.Capabilities) channel.Outbound { return textOutboundFor(msg) }, true
	case protocol.EventSessionState:
		p, isPayload := ev.Payload.(protocol.SessionStatePayload)
		if !isPayload {
			return nil, false
		}
		var msg string
		switch p.Kind {
		case protocol.SessionSettled:
			msg = "Session settled."
		case protocol.SessionRebound:
			msg = "Session rebound after a harness restart."
		default:
			return nil, false
		}
		return func(channel.Capabilities) channel.Outbound { return textOutboundFor(msg) }, true
	default:
		return nil, false
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
