package gateway_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/channel/fake"
	"github.com/lipstick-dev/lipstick/gateway"
	"github.com/lipstick-dev/lipstick/gateway/edge"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/mem"
)

type sink struct {
	mu       sync.Mutex
	accepted []acceptedTurn
}

type acceptedTurn struct {
	sessionID string
	input     protocol.Input
}

func (s *sink) Accept(_ context.Context, sessionID string, in protocol.Input) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accepted = append(s.accepted, acceptedTurn{sessionID: sessionID, input: in})
	return nil
}

func (s *sink) turns() []acceptedTurn {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]acceptedTurn, len(s.accepted))
	copy(out, s.accepted)
	return out
}

type decision struct {
	sessionID  string
	approvalID string
	decision   protocol.ApprovalDecision
	reason     string
}

type approver struct {
	mu   sync.Mutex
	got  []decision
	fail error
}

func (a *approver) Resolve(_ context.Context, sessionID, approvalID string, d protocol.ApprovalDecision, reason string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.got = append(a.got, decision{sessionID, approvalID, d, reason})
	return a.fail
}

func (a *approver) decisions() []decision {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]decision, len(a.got))
	copy(out, a.got)
	return out
}

type fixture struct {
	svc      *gateway.Service
	registry *mem.Store
	events   *mem.EventLog
	outbox   *gateway.MemoryOutbox
	sink     *sink
	approver *approver
	ch       *fake.Channel
	now      time.Time
}

func newFixture(t *testing.T, caps channel.Capabilities, opts ...func(*gateway.Config)) *fixture {
	t.Helper()
	f := &fixture{
		registry: mem.NewStore(),
		events:   mem.NewEventLog(),
		outbox:   gateway.NewMemoryOutbox(10),
		sink:     &sink{},
		approver: &approver{},
		ch:       fake.New(fake.Options{Caps: caps}),
		now:      time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC),
	}
	cfg := gateway.Config{
		AgentInstanceID: "main",
		Registry:        f.registry,
		Events:          f.events,
		Outbox:          f.outbox,
		Sink:            f.sink,
		Approver:        f.approver,
		Now:             func() time.Time { return f.now },
		ApprovalTimeout: 10 * time.Minute,
	}
	for _, o := range opts {
		o(&cfg)
	}
	svc, err := gateway.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Register(f.ch); err != nil {
		t.Fatal(err)
	}
	f.svc = svc
	return f
}

func textInbound(chanName, user, text string) channel.Inbound {
	return channel.Inbound{
		MessageID: "m1",
		Channel:   chanName,
		Surface:   channel.Surface{Kind: channel.SurfaceDM, ID: user},
		From:      channel.Identity{Channel: chanName, User: user},
		Blocks:    []protocol.Block{{Type: protocol.BlockText, Text: text}},
	}
}

func TestSessionKeyIsDeterministic(t *testing.T) {
	cases := []struct {
		agent, chanName, kind, id string
		want                      string
	}{
		{"main", "telegram", "dm", "42", "main::telegram:dm:42"},
		{"main", "feishu", "group", "oc_9", "main::feishu:group:oc_9"},
		{"team", "slack", "thread", "T1", "team::slack:thread:T1"},
	}
	for _, tc := range cases {
		got := gateway.SessionKey(tc.agent, tc.chanName, channel.Surface{Kind: channel.SurfaceKind(tc.kind), ID: tc.id})
		if got != tc.want {
			t.Fatalf("session key = %q, want %q", got, tc.want)
		}
	}
}

func TestInboundCreatesSessionOnce(t *testing.T) {
	f := newFixture(t, fake.AllCaps())
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "hi")); err != nil {
			t.Fatal(err)
		}
	}
	turns := f.sink.turns()
	if len(turns) != 3 {
		t.Fatalf("sink got %d turns, want 3", len(turns))
	}
	for _, turn := range turns {
		if turn.sessionID != turns[0].sessionID {
			t.Fatalf("session id changed across messages: %q vs %q", turn.sessionID, turns[0].sessionID)
		}
	}
	routes, err := f.registry.Routes().ListByInstance(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 1 {
		t.Fatalf("routes = %d, want 1", len(routes))
	}
	if routes[0].SessionKey != "main::fake:dm:u1" {
		t.Fatalf("route key = %q", routes[0].SessionKey)
	}
}

// A channel that cannot push must not lose messages: they are queued and
// flushed the moment the user speaks again (Rasa's degradation rule).
func TestCapabilityDegradationQueuesThenFlushes(t *testing.T) {
	f := newFixture(t, channel.Capabilities{}) // text only, no proactive push
	ctx := context.Background()

	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "hi")); err != nil {
		t.Fatal(err)
	}
	route, err := f.registry.Routes().Get(ctx, "main::fake:dm:u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DispatchEvent(ctx, route.SessionID, protocol.Event{
		Type: protocol.EventTurnCompleted, Payload: protocol.TurnCompletedPayload{StopReason: "stop"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := len(f.ch.Sent()); got != 0 {
		t.Fatalf("adapter sent %d messages to a non-push channel, want 0", got)
	}
	if got := f.outbox.Len(ctx, route.SessionKey); got != 1 {
		t.Fatalf("outbox depth = %d, want 1", got)
	}

	// Next inbound flushes before the turn is handed to the host.
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "again")); err != nil {
		t.Fatal(err)
	}
	sent := f.ch.Sent()
	if len(sent) != 1 || sent[0].Text() != "Turn complete." {
		t.Fatalf("flushed = %+v", sent)
	}
	if got := f.outbox.Len(ctx, route.SessionKey); got != 0 {
		t.Fatalf("outbox depth after flush = %d, want 0", got)
	}
}

func TestApprovalRendersControlsWhenSupported(t *testing.T) {
	f := newFixture(t, fake.AllCaps())
	ctx := context.Background()
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "hi")); err != nil {
		t.Fatal(err)
	}
	route, _ := f.registry.Routes().Get(ctx, "main::fake:dm:u1")

	if err := f.svc.DispatchEvent(ctx, route.SessionID, protocol.Event{
		Type: protocol.EventApprovalRequest,
		Payload: protocol.ApprovalRequestPayload{
			ApprovalID: "ap-1",
			Kind:       protocol.ApprovalCommandExecution,
			Title:      "rm -rf dist/",
		},
	}); err != nil {
		t.Fatal(err)
	}
	sent := f.ch.Sent()
	if len(sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sent))
	}
	if len(sent[0].Controls) != 2 {
		t.Fatalf("controls = %d, want 2", len(sent[0].Controls))
	}
	if sent[0].Controls[0].Action != gateway.ActionApprovalAllow || sent[0].Controls[0].Ref != "ap-1" {
		t.Fatalf("control = %+v", sent[0].Controls[0])
	}
	if f.svc.PendingApprovals() != 1 {
		t.Fatalf("pending approvals = %d, want 1", f.svc.PendingApprovals())
	}
}

func TestApprovalDegradesToReplyGrammar(t *testing.T) {
	f := newFixture(t, channel.Capabilities{ProactivePush: true}) // no interactive components
	ctx := context.Background()
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "hi")); err != nil {
		t.Fatal(err)
	}
	route, _ := f.registry.Routes().Get(ctx, "main::fake:dm:u1")
	if err := f.svc.DispatchEvent(ctx, route.SessionID, protocol.Event{
		Type: protocol.EventApprovalRequest,
		Payload: protocol.ApprovalRequestPayload{
			ApprovalID: "ap-7", Kind: protocol.ApprovalCommandExecution, Title: "deploy",
		},
	}); err != nil {
		t.Fatal(err)
	}
	sent := f.ch.Sent()
	if len(sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sent))
	}
	if len(sent[0].Controls) != 0 {
		t.Fatalf("text-only channel got %d controls", len(sent[0].Controls))
	}
	if !strings.Contains(sent[0].Text(), `"allow ap-7"`) {
		t.Fatalf("prompt lacks reply grammar: %q", sent[0].Text())
	}
}

func TestInteractionResolvesApprovalAndAcks(t *testing.T) {
	f := newFixture(t, fake.AllCaps())
	ctx := context.Background()
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "hi")); err != nil {
		t.Fatal(err)
	}
	route, _ := f.registry.Routes().Get(ctx, "main::fake:dm:u1")
	if err := f.svc.DispatchEvent(ctx, route.SessionID, protocol.Event{
		Type: protocol.EventApprovalRequest,
		Payload: protocol.ApprovalRequestPayload{
			ApprovalID: "ap-1", Kind: protocol.ApprovalCommandExecution, Title: "rm -rf dist/",
		},
	}); err != nil {
		t.Fatal(err)
	}

	f.ch.AllowInteraction("tok-1")
	press := textInbound("fake", "u1", "")
	press.Interaction = &channel.Interaction{Token: "tok-1", Action: gateway.ActionApprovalAllow, Ref: "ap-1"}
	if err := f.svc.HandleInbound(ctx, press); err != nil {
		t.Fatal(err)
	}

	ds := f.approver.decisions()
	if len(ds) != 1 || ds[0].decision != protocol.DecisionAllow || ds[0].approvalID != "ap-1" {
		t.Fatalf("decisions = %+v", ds)
	}
	if acks := f.ch.Acks(); len(acks) != 1 || acks[0].Token != "tok-1" {
		t.Fatalf("acks = %+v", acks)
	}
	// The user sees the outcome in the same conversation.
	sent := f.ch.Sent()
	last := sent[len(sent)-1]
	if !strings.Contains(last.Text(), "Approved ap-1") {
		t.Fatalf("resolution text = %q", last.Text())
	}
	if f.svc.PendingApprovals() != 0 {
		t.Fatalf("pending approvals = %d, want 0", f.svc.PendingApprovals())
	}
}

func TestTypedApprovalReplyResolvesApproval(t *testing.T) {
	f := newFixture(t, channel.Capabilities{ProactivePush: true})
	ctx := context.Background()
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "hi")); err != nil {
		t.Fatal(err)
	}
	route, _ := f.registry.Routes().Get(ctx, "main::fake:dm:u1")
	if err := f.svc.DispatchEvent(ctx, route.SessionID, protocol.Event{
		Type:    protocol.EventApprovalRequest,
		Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap-3", Title: "rm"},
	}); err != nil {
		t.Fatal(err)
	}

	before := len(f.sink.turns())
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "deny ap-3")); err != nil {
		t.Fatal(err)
	}
	ds := f.approver.decisions()
	if len(ds) != 1 || ds[0].decision != protocol.DecisionDeny {
		t.Fatalf("decisions = %+v", ds)
	}
	// The decision must not be forwarded to the agent as chat text.
	if got := len(f.sink.turns()); got != before {
		t.Fatalf("sink received %d extra turns, want 0", got-before)
	}
}

func TestApprovalTimeoutAutoDeclines(t *testing.T) {
	f := newFixture(t, fake.AllCaps())
	ctx := context.Background()
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "hi")); err != nil {
		t.Fatal(err)
	}
	route, _ := f.registry.Routes().Get(ctx, "main::fake:dm:u1")
	if err := f.svc.DispatchEvent(ctx, route.SessionID, protocol.Event{
		Type:    protocol.EventApprovalRequest,
		Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap-9", Title: "rm"},
	}); err != nil {
		t.Fatal(err)
	}
	if n := f.svc.SweepApprovals(ctx); n != 0 {
		t.Fatalf("swept %d before deadline", n)
	}

	f.now = f.now.Add(11 * time.Minute)
	if n := f.svc.SweepApprovals(ctx); n != 1 {
		t.Fatalf("swept %d after deadline, want 1", n)
	}
	ds := f.approver.decisions()
	if len(ds) != 1 || ds[0].decision != protocol.DecisionDeny || ds[0].reason != "timeout" {
		t.Fatalf("decisions = %+v", ds)
	}
	if f.svc.PendingApprovals() != 0 {
		t.Fatalf("pending = %d, want 0", f.svc.PendingApprovals())
	}
	// Silence must be visible to the user, not a dangling prompt.
	sent := f.ch.Sent()
	if !strings.Contains(sent[len(sent)-1].Text(), "Denied ap-9 (timeout)") {
		t.Fatalf("timeout message = %q", sent[len(sent)-1].Text())
	}
}

func TestHostResolvedApprovalCancelsTimeout(t *testing.T) {
	f := newFixture(t, fake.AllCaps())
	ctx := context.Background()
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "hi")); err != nil {
		t.Fatal(err)
	}
	route, _ := f.registry.Routes().Get(ctx, "main::fake:dm:u1")
	if err := f.svc.DispatchEvent(ctx, route.SessionID, protocol.Event{
		Type:    protocol.EventApprovalRequest,
		Payload: protocol.ApprovalRequestPayload{ApprovalID: "ap-2", Title: "rm"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DispatchEvent(ctx, route.SessionID, protocol.Event{
		Type:    protocol.EventApprovalResolved,
		Payload: protocol.ApprovalResolvedPayload{ApprovalID: "ap-2", Decision: protocol.DecisionAllow},
	}); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Hour)
	if n := f.svc.SweepApprovals(ctx); n != 0 {
		t.Fatalf("swept %d already-resolved approvals, want 0", n)
	}
}

func TestPairingRequiredRepliesInsteadOfSilence(t *testing.T) {
	reg := mem.NewStore()
	f := newFixture(t, fake.AllCaps(), func(cfg *gateway.Config) {
		cfg.Guard = edge.New(edge.Config{
			Registry:       reg,
			OwnerPrincipal: "owner",
			NewCode:        func() (string, error) { return "424242", nil },
		})
	})
	ctx := context.Background()
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "stranger", "hi")); err != nil {
		t.Fatal(err)
	}
	if got := len(f.sink.turns()); got != 0 {
		t.Fatalf("sink received %d turns from unpaired identity, want 0", got)
	}
	sent := f.ch.Sent()
	if len(sent) != 1 || !strings.Contains(sent[0].Text(), "pairing") {
		t.Fatalf("reply = %+v", sent)
	}
}

func TestDuplicateChannelRejected(t *testing.T) {
	f := newFixture(t, fake.AllCaps())
	if err := f.svc.Register(fake.New(fake.Options{Name: "fake"})); !errors.Is(err, gateway.ErrDuplicateChannel) {
		t.Fatalf("duplicate register = %v, want ErrDuplicateChannel", err)
	}
}

func TestDispatchEventIgnoresEphemeralAndUnroutedSessions(t *testing.T) {
	f := newFixture(t, fake.AllCaps())
	ctx := context.Background()
	// Ephemeral streaming event: belongs to the HTTP face, never a chat push.
	if err := f.svc.DispatchEvent(ctx, "s-unknown", protocol.Event{
		Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "hi"},
	}); err != nil {
		t.Fatal(err)
	}
	// Durable event for a CLI-only session: no route, not an error.
	if err := f.svc.DispatchEvent(ctx, "s-cli-only", protocol.Event{
		Type: protocol.EventTurnCompleted, Payload: protocol.TurnCompletedPayload{StopReason: "stop"},
	}); err != nil {
		t.Fatalf("unrouted durable event = %v, want nil", err)
	}
	if got := len(f.ch.Sent()); got != 0 {
		t.Fatalf("sent %d messages, want 0", got)
	}
}

func TestAuditRecordsTraffic(t *testing.T) {
	f := newFixture(t, fake.AllCaps())
	ctx := context.Background()
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "audit me")); err != nil {
		t.Fatal(err)
	}
	events, err := f.events.Read(ctx, "gateway", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 {
		t.Fatal("no audit events recorded")
	}
	if events[0].Type != protocol.EventAudit {
		t.Fatalf("audit event type = %q", events[0].Type)
	}
}

// A channel may pin a model for the sessions it starts (fast model on a phone,
// strong model on a desktop). The decision is recorded on the session so the
// binder can pass it to the harness; lipstick never proxies model traffic.
func TestModelPreferenceIsRecordedOnTheSession(t *testing.T) {
	f := newFixture(t, fake.AllCaps(), func(cfg *gateway.Config) {
		cfg.Models = gateway.ModelResolverFunc(func(_ context.Context, chanName string, s channel.Surface) (gateway.ModelPreference, bool) {
			if chanName == "fake" && s.Kind == channel.SurfaceDM {
				return gateway.ModelPreference{Provider: "anthropic", Model: "claude-fast"}, true
			}
			return gateway.ModelPreference{}, false
		})
	})
	ctx := context.Background()

	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "hi")); err != nil {
		t.Fatal(err)
	}
	route, err := f.registry.Routes().Get(ctx, "main::fake:dm:u1")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := f.registry.Sessions().Get(ctx, route.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Provider != "anthropic" || rec.Model != "claude-fast" {
		t.Fatalf("session model = %q/%q, want anthropic/claude-fast", rec.Provider, rec.Model)
	}
}

// No resolver (or no match) must leave the session on the harness default
// rather than inventing a model.
func TestModelPreferenceDefaultsToHarnessDefault(t *testing.T) {
	f := newFixture(t, fake.AllCaps())
	ctx := context.Background()
	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "hi")); err != nil {
		t.Fatal(err)
	}
	route, _ := f.registry.Routes().Get(ctx, "main::fake:dm:u1")
	rec, err := f.registry.Sessions().Get(ctx, route.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Provider != "" || rec.Model != "" {
		t.Fatalf("session model = %q/%q, want empty (harness default)", rec.Provider, rec.Model)
	}
}

// A daemon whose user is on a phone must receive the answer, not only an
// approval prompt and "Turn complete.".
func TestAgentMessageIsDeliveredAsNotification(t *testing.T) {
	f := newFixture(t, fake.AllCaps())
	ctx := context.Background()

	if err := f.svc.HandleInbound(ctx, textInbound("fake", "u1", "what is the plan?")); err != nil {
		t.Fatal(err)
	}
	turns := f.sink.turns()
	if len(turns) != 1 {
		t.Fatalf("turns = %d", len(turns))
	}

	err := f.svc.DispatchEvent(ctx, turns[0].sessionID, protocol.Event{
		Type:    protocol.EventAgentMessage,
		Payload: protocol.AgentMessagePayload{Text: "ship it on Friday"},
	})
	if err != nil {
		t.Fatal(err)
	}
	sent := f.ch.Sent()
	if len(sent) != 1 || !strings.Contains(sent[0].Text(), "ship it on Friday") {
		t.Fatalf("sent = %+v", sent)
	}
}

func TestNotifyPrincipalSpeaksFirst(t *testing.T) {
	f := newFixture(t, fake.AllCaps())
	ctx := context.Background()
	now := time.Now()
	if err := f.registry.Identities().UpsertPrincipal(ctx, storage.PrincipalRecord{
		ID: "owner", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.registry.Identities().Bind(ctx, storage.IdentityBinding{
		PrincipalID: "owner", Channel: "fake", UserID: "42", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.NotifyPrincipal(ctx, "owner", "Memory consolidated."); err != nil {
		t.Fatal(err)
	}
	sent := f.ch.Sent()
	if len(sent) != 1 || sent[0].To.User != "42" || !strings.Contains(sent[0].Text(), "Memory consolidated") {
		t.Fatalf("sent = %+v", sent)
	}
	if err := f.svc.NotifyPrincipal(ctx, "nobody", "hi"); err != nil {
		t.Fatal(err)
	}
	if len(f.ch.Sent()) != 1 {
		t.Fatal("an unknown principal was told something")
	}
}
