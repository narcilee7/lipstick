// Package channel defines the duplex channel contract: the boundary where
// messages enter lipstick from a platform (a person's DM, a group, a thread,
// a terminal) and where lipstick reaches back out to that person.
//
// A Channel adapter is a thin translation layer — "platform format in,
// unified format out". No agent logic lives here, and no adapter may leak
// platform specifics into the rest of the system: the gateway speaks
// Inbound/Outbound only.
//
// Capability asymmetry is the central design constraint (see
// documents/research/2026-12-12-duplex-channels.md). Not every platform can
// push proactively, and not every platform can render buttons. Adapters
// declare what they can do; the gateway degrades, never fails.
package channel

import (
	"context"
	"errors"
	"time"

	"github.com/lipstick-dev/lipstick/protocol"
)

// Adapter names are stable identifiers persisted in routing records.
const (
	NameTerminal = "terminal"
	NameTelegram = "telegram"
	NameFeishu   = "feishu"
	NameSlack    = "slack"
)

// SurfaceKind classifies where a conversation lives. The kind participates in
// deterministic session key derivation, so it must be stable across restarts.
type SurfaceKind string

const (
	SurfaceDM       SurfaceKind = "dm"
	SurfaceGroup    SurfaceKind = "group"
	SurfaceThread   SurfaceKind = "thread"
	SurfaceTerminal SurfaceKind = "terminal"
)

// Surface is the addressable place inside a channel: a DM with one user, a
// group, a thread inside a group.
type Surface struct {
	Kind SurfaceKind
	ID   string
}

// String renders the surface as it appears inside a session key:
// "dm:42", "group:C123456".
func (s Surface) String() string {
	if s.ID == "" {
		return string(s.Kind)
	}
	return string(s.Kind) + ":" + s.ID
}

// Identity is a platform-scoped user handle. The same person has many of
// these; identity binding maps them onto one Principal.
type Identity struct {
	Channel string // adapter name, e.g. NameTelegram
	User    string // platform user id
}

// Transport is how the adapter receives inbound traffic. Local-first
// deployments prefer outbound-initiated transports (polling, long
// connection) because they need no public callback address.
type Transport string

const (
	TransportPolling        Transport = "polling"
	TransportLongConnection Transport = "long_connection"
	TransportWebhook        Transport = "webhook"
	TransportStdin          Transport = "stdin"
)

// Capabilities is what a channel can actually do, not what the platform's
// marketing page claims. The gateway degrades per flag.
type Capabilities struct {
	// ProactivePush: the adapter can reach the user without them having
	// spoken first. When false, outbound is queued and flushed on the
	// user's next inbound.
	ProactivePush bool
	// InteractiveComponents: the adapter can render buttons/cards carrying
	// a callback token. When false, approvals degrade to text.
	InteractiveComponents bool
	// StoreAndForward: the platform itself holds undelivered messages and
	// replays them later (WhatsApp's session window, store-and-forward
	// queues). When true the gateway may hand off and forget; when false it
	// keeps its own outbox.
	StoreAndForward bool
}

// ChannelInfo is the adapter's identity plus its effective capabilities.
type ChannelInfo struct {
	Name      string
	Version   string
	Transport Transport
	Caps      Capabilities
}

// AllowsOutbound reports whether the adapter can be handed a message right
// now without lipstick holding it.
func (c Capabilities) AllowsOutbound() bool { return c.ProactivePush || c.StoreAndForward }

// Interaction is a UI callback: a button press, a card action, a slash
// command synthesized into structured form. Adapters normalize platform
// payloads into this shape and keep the raw form for pass-through.
type Interaction struct {
	// Token is the adapter-issued callback token. It is opaque to the
	// gateway and used for AckInteraction.
	Token string
	// Action is the canonical action id, e.g. ActionApprovalAllow.
	Action string
	// Ref is the domain object the interaction refers to, e.g. an
	// approval id.
	Ref string
	// Data is the platform-native callback payload.
	Data []byte
}

// Inbound is one normalized message entering lipstick.
type Inbound struct {
	// MessageID is the platform's id for this message (idempotency key).
	MessageID  string
	Channel    string
	Surface    Surface
	From       Identity
	Blocks     []protocol.Block
	ReceivedAt time.Time
	// Interaction is non-nil when the inbound is a UI callback rather than
	// typed text.
	Interaction *Interaction
}

// Text concatenates the text blocks, for adapters that can only send text.
func (in Inbound) Text() string { return textOf(in.Blocks) }

// ControlStyle hints the platform's visual weight for a control.
type ControlStyle string

const (
	StyleDefault ControlStyle = ""
	StylePrimary ControlStyle = "primary" // approve / confirm
	StyleDanger  ControlStyle = "danger"  // deny / destructive
)

// Control is a rendered interactive element. Adapters that cannot render
// them degrade to a text line listing the action ids.
type Control struct {
	Action string
	Label  string
	// Ref identifies the domain object the control acts on. It travels back
	// in Interaction.Ref.
	Ref   string
	Style ControlStyle
}

// Outbound is one normalized message leaving lipstick.
type Outbound struct {
	To       Identity
	Surface  Surface
	Blocks   []protocol.Block
	Controls []Control
	// UpdateRef, when set, asks the adapter to edit an earlier message in
	// place instead of sending a new one (approval resolved, streaming
	// status). Adapters without in-place editing send a new message.
	UpdateRef string
}

// Text concatenates the text blocks.
func (o Outbound) Text() string { return textOf(o.Blocks) }

// DeliveryMode reports whether the message left lipstick or is being held.
type DeliveryMode string

const (
	// Delivered means the adapter accepted the message for transmission.
	Delivered DeliveryMode = "delivered"
	// Queued means lipstick is holding it for the user's next inbound.
	Queued DeliveryMode = "queued"
)

// Delivery is the outcome of Send. MessageID is adapter-assigned and may be
// empty for held messages.
type Delivery struct {
	MessageID string
	Mode      DeliveryMode
	// QueuedReason is set when Mode is Queued, for audit.
	QueuedReason string
}

// InteractionAck answers a UI callback. Platforms impose deadlines (Feishu
// requires a response within 3 seconds, Telegram spins the button until
// answered), so AckInteraction must not block on downstream work.
type InteractionAck struct {
	Token   string
	Action  string
	Message string // toast / inline notice text
}

// Errors an adapter returns. The gateway maps them to degradation or audit
// without leaking platform detail upstream.
var (
	// ErrInteractionExpired: the callback token is unknown, already used,
	// or past the platform deadline. The resolution never reached us; the
	// domain object stays in its previous state.
	ErrInteractionExpired = errors.New("channel: interaction expired")
	// ErrClosed: the adapter is shutting down.
	ErrClosed = errors.New("channel: closed")
	// ErrUnsupported: the adapter cannot represent this message at all
	// (not a capability gap — a content gap, e.g. an image on a
	// text-only transport). Capability gaps degrade silently instead.
	ErrUnsupported = errors.New("channel: unsupported content")
)

// InboundHandler receives normalized inbound messages. Run owns the loop;
// the handler is called from it and must not block indefinitely.
type InboundHandler interface {
	HandleInbound(ctx context.Context, in Inbound) error
}

// InboundHandlerFunc adapts a function to InboundHandler.
type InboundHandlerFunc func(ctx context.Context, in Inbound) error

// HandleInbound implements InboundHandler.
func (f InboundHandlerFunc) HandleInbound(ctx context.Context, in Inbound) error { return f(ctx, in) }

// Channel is the duplex contract every adapter implements. Implementations
// must pass the shared suite in channel/conformance.
type Channel interface {
	// Info reports the adapter identity and effective capabilities.
	Info() ChannelInfo
	// Run starts the inbound loop and blocks until ctx is canceled or the
	// transport fails. The handler is called for each normalized inbound.
	Run(ctx context.Context, h InboundHandler) error
	// Send delivers one outbound message, degrading unsupported optional
	// fields instead of failing.
	Send(ctx context.Context, out Outbound) (Delivery, error)
	// AckInteraction answers a UI callback within the platform deadline.
	AckInteraction(ctx context.Context, ack InteractionAck) error
}

func textOf(blocks []protocol.Block) string {
	var s string
	for _, b := range blocks {
		if b.Type == protocol.BlockText {
			if s != "" {
				s += "\n"
			}
			s += b.Text
		}
	}
	return s
}
