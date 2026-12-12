// Package feishu adapts Feishu/Lark to the channel contract.
//
// Transport, auth, token caching, event decryption and the WebSocket client all
// come from the official SDK (github.com/larksuite/oapi-sdk-go/v3). That choice
// is deliberate: long-connection event subscription — the local-first mode that
// needs no public callback URL — is only implemented in the official SDK, while
// chyroc/lark covers REST only.
//
// This file decides the mapping: which Feishu shape is which canonical shape,
// which capability claims are honest, and where Feishu's platform constraints
// (3-second card callback response, chat_id addressing) surface.
package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	"github.com/larksuite/oapi-sdk-go/v3/ws"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/protocol"
)

// Capabilities Feishu actually provides: bots push into chats without the user
// speaking first, cards carry callback components, and there is no
// store-and-forward window.
func Capabilities() channel.Capabilities {
	return channel.Capabilities{
		ProactivePush:         true,
		InteractiveComponents: true,
		StoreAndForward:       false,
	}
}

// Options configure the adapter.
type Options struct {
	// AppID and AppSecret identify the Feishu app.
	AppID     string
	AppSecret string
	// VerificationToken and EncryptKey are only needed for webhook mode.
	VerificationToken string
	EncryptKey        string
	// OpenBaseURL overrides the API base (tests, or a Lark deployment).
	OpenBaseURL string
	// NewClient injects a client (tests). Nil builds one from AppID/Secret.
	NewClient func() (Client, error)
}

// Client is the narrow slice of the SDK this adapter uses, which keeps the
// adapter testable without network access.
type Client interface {
	CreateMessage(ctx context.Context, chatID, msgType, content string) (messageID string, err error)
	PatchMessage(ctx context.Context, messageID, content string) error
}

// Channel is a Feishu adapter.
type Channel struct {
	info       channel.ChannelInfo
	client     Client
	dispatcher *dispatcher.EventDispatcher
	handler    atomic.Pointer[channel.InboundHandler]

	appID     string
	appSecret string
}

var _ channel.Channel = (*Channel)(nil)

// New builds the adapter. It does not contact Feishu until Run or Send.
func New(opts Options) (*Channel, error) {
	if opts.NewClient == nil && (opts.AppID == "" || opts.AppSecret == "") {
		return nil, errors.New("feishu: AppID and AppSecret are required")
	}
	c := &Channel{
		info: channel.ChannelInfo{
			Name:      channel.NameFeishu,
			Version:   "1",
			Transport: channel.TransportLongConnection,
			Caps:      Capabilities(),
		},
		appID:     opts.AppID,
		appSecret: opts.AppSecret,
	}
	if opts.NewClient != nil {
		client, err := opts.NewClient()
		if err != nil {
			return nil, err
		}
		c.client = client
	} else {
		sdkOpts := []lark.ClientOptionFunc{lark.WithEnableTokenCache(true)}
		if opts.OpenBaseURL != "" {
			sdkOpts = append(sdkOpts, lark.WithOpenBaseUrl(opts.OpenBaseURL))
		}
		c.client = &sdkClient{api: lark.NewClient(opts.AppID, opts.AppSecret, sdkOpts...)}
	}

	d := dispatcher.NewEventDispatcher(opts.VerificationToken, opts.EncryptKey)
	d.OnP2MessageReceiveV1(func(ctx context.Context, ev *larkim.P2MessageReceiveV1) error {
		in, ok := InboundFromMessage(ev)
		if !ok {
			return nil
		}
		return c.deliver(ctx, in)
	})
	// Feishu requires a response to a card callback within 3 seconds; the
	// SDK sends whatever this returns, which is also why AckInteraction is a
	// no-op for this adapter.
	d.OnP2CardActionTrigger(func(ctx context.Context, ev *callback.CardActionTriggerEvent) (*callback.CardActionTriggerResponse, error) {
		// Always answer, never error: an error would make the SDK retry a
		// callback that was already consumed. Failures become a toast.
		return c.handleCardAction(ctx, ev), nil
	})
	c.dispatcher = d
	return c, nil
}

// Info implements channel.Channel.
func (c *Channel) Info() channel.ChannelInfo { return c.info }

// Run implements channel.Channel over the SDK's long-connection client: no
// public callback address, which is what local-first deployments need. Event
// decryption, reconnect and heartbeat all live in the SDK.
func (c *Channel) Run(ctx context.Context, h channel.InboundHandler) error {
	if c.appID == "" || c.appSecret == "" {
		return errors.New("feishu: long connection requires AppID and AppSecret")
	}
	c.handler.Store(&h)
	defer c.handler.Store(nil)
	cli := ws.NewClient(c.appID, c.appSecret, ws.WithEventHandler(c.dispatcher))
	if err := cli.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return ctx.Err()
}

// handleCardAction translates a card press and reports the outcome to Feishu as
// a toast. It has no error return on purpose: the callback is answered either
// way, so retrying it would duplicate the decision.
func (c *Channel) handleCardAction(ctx context.Context, ev *callback.CardActionTriggerEvent) *callback.CardActionTriggerResponse {
	in, ok := InboundFromCardAction(ev)
	if !ok {
		return nil
	}
	if err := c.deliver(ctx, in); err != nil {
		return &callback.CardActionTriggerResponse{
			Toast: &callback.Toast{Type: "error", Content: "failed to handle action"},
		}
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "success", Content: "received"},
	}
}

// DispatchWebhook handles one HTTP callback body. The returned response body is
// what Feishu expects: the SDK owns challenge handling, decryption and the
// 3-second card callback contract.
func (c *Channel) DispatchWebhook(ctx context.Context, body []byte, header map[string][]string) (status int, resp []byte) {
	req := &larkevent.EventReq{Body: body, Header: header}
	eventResp := c.dispatcher.Handle(ctx, req)
	return eventResp.StatusCode, eventResp.Body
}

// Send implements channel.Channel. Cards render controls when present; text
// otherwise. UpdateRef patches an existing card in place.
func (c *Channel) Send(ctx context.Context, out channel.Outbound) (channel.Delivery, error) {
	chatID := out.Surface.ID
	if len(out.Controls) > 0 {
		content := cardContent(out.Text(), out.Controls)
		if out.UpdateRef != "" {
			if err := c.client.PatchMessage(ctx, out.UpdateRef, content); err != nil {
				return channel.Delivery{}, fmt.Errorf("feishu: patch: %w", err)
			}
			return channel.Delivery{MessageID: out.UpdateRef, Mode: channel.Delivered}, nil
		}
		id, err := c.client.CreateMessage(ctx, chatID, "interactive", content)
		if err != nil {
			return channel.Delivery{}, fmt.Errorf("feishu: send card: %w", err)
		}
		return channel.Delivery{MessageID: id, Mode: channel.Delivered}, nil
	}

	// Text messages carry a JSON payload, not a bare string.
	payload, err := json.Marshal(map[string]string{"text": out.Text()})
	if err != nil {
		return channel.Delivery{}, err
	}
	id, err := c.client.CreateMessage(ctx, chatID, "text", string(payload))
	if err != nil {
		return channel.Delivery{}, fmt.Errorf("feishu: send text: %w", err)
	}
	return channel.Delivery{MessageID: id, Mode: channel.Delivered}, nil
}

// AckInteraction implements channel.Channel. Feishu answers card callbacks in
// the callback HTTP response itself, which the SDK already sent by the time we
// get here — there is no separate acknowledge call to make.
func (c *Channel) AckInteraction(context.Context, channel.InteractionAck) error { return nil }

func (c *Channel) deliver(ctx context.Context, in channel.Inbound) error {
	h := c.handler.Load()
	if h == nil {
		return nil
	}
	return (*h).HandleInbound(ctx, in)
}

// InboundFromMessage translates a Feishu message event.
func InboundFromMessage(ev *larkim.P2MessageReceiveV1) (channel.Inbound, bool) {
	if ev == nil || ev.Event == nil || ev.Event.Message == nil {
		return channel.Inbound{}, false
	}
	m := ev.Event.Message
	if m.ChatId == nil || m.ChatType == nil {
		return channel.Inbound{}, false
	}
	text := textOfContent(m.MessageType, m.Content)
	if text == "" {
		return channel.Inbound{}, false
	}
	in := channel.Inbound{
		MessageID:  deref(m.MessageId),
		Channel:    channel.NameFeishu,
		Surface:    surfaceOf(deref(m.ChatType), *m.ChatId),
		Blocks:     []protocol.Block{{Type: protocol.BlockText, Text: text}},
		ReceivedAt: time.Now(),
	}
	if ev.Event.Sender != nil && ev.Event.Sender.SenderId != nil {
		in.From = channel.Identity{Channel: channel.NameFeishu, User: deref(ev.Event.Sender.SenderId.OpenId)}
	}
	return in, true
}

// InboundFromCardAction translates a card button press.
//
// The card callback context carries only the chat id, not whether it is a DM or
// a group. Because the gateway derives the session key from the surface, and a
// mismatch would route a button press into a different session than the message
// that produced it, Feishu surfaces are always labeled the same kind. The chat
// id still isolates conversations.
func InboundFromCardAction(ev *callback.CardActionTriggerEvent) (channel.Inbound, bool) {
	if ev == nil || ev.Event == nil || ev.Event.Context == nil {
		return channel.Inbound{}, false
	}
	ctxv := ev.Event.Context
	if ctxv.OpenChatID == "" {
		return channel.Inbound{}, false
	}
	action, ref := decodeActionValue(ev.Event.Action)
	if action == "" {
		return channel.Inbound{}, false
	}
	in := channel.Inbound{
		MessageID:  ctxv.OpenMessageID,
		Channel:    channel.NameFeishu,
		Surface:    channel.Surface{Kind: channel.SurfaceGroup, ID: ctxv.OpenChatID},
		ReceivedAt: time.Now(),
		Interaction: &channel.Interaction{
			Action: action,
			Ref:    ref,
		},
	}
	if ev.Event.Operator != nil {
		in.From = channel.Identity{Channel: channel.NameFeishu, User: ev.Event.Operator.OpenID}
	}
	return in, true
}

// surfaceOf labels every Feishu chat with one stable kind: card callbacks do
// not report chat type, and an inconsistent kind would split a conversation's
// session key between the message path and the button path.
func surfaceOf(_, chatID string) channel.Surface {
	return channel.Surface{Kind: channel.SurfaceGroup, ID: chatID}
}

// textOfContent extracts plain text from a message content JSON. Non-text
// message types are represented by a marker instead of being dropped silently.
func textOfContent(msgType, content *string) string {
	if content == nil {
		return ""
	}
	if msgType != nil && *msgType != "text" && *msgType != "post" {
		return "[" + *msgType + "]"
	}
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(*content), &payload); err != nil {
		return *content
	}
	return payload.Text
}

// cardContent renders controls as a Feishu card. Button values carry the
// canonical action and ref, which is what InboundFromCardAction decodes.
func cardContent(text string, controls []channel.Control) string {
	type button struct {
		Tag   string            `json:"tag"`
		Text  map[string]string `json:"text"`
		Type  string            `json:"type,omitempty"`
		Value map[string]string `json:"value"`
	}
	buttons := make([]button, 0, len(controls))
	for _, ctrl := range controls {
		style := "default"
		switch ctrl.Style {
		case channel.StylePrimary:
			style = "primary"
		case channel.StyleDanger:
			style = "danger"
		}
		buttons = append(buttons, button{
			Tag:   "button",
			Text:  map[string]string{"tag": "plain_text", "content": ctrl.Label},
			Type:  style,
			Value: map[string]string{"action": ctrl.Action, "ref": ctrl.Ref},
		})
	}
	card := map[string]any{
		"config": map[string]any{"wide_screen_mode": true},
		"elements": []any{
			map[string]any{"tag": "div", "text": map[string]string{"tag": "lark_md", "content": text}},
			map[string]any{"tag": "action", "actions": buttons},
		},
	}
	raw, err := json.Marshal(card)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// decodeActionValue reads the canonical action and ref out of a card value.
func decodeActionValue(a *callback.CallBackAction) (action, ref string) {
	if a == nil || a.Value == nil {
		return "", ""
	}
	if v, ok := a.Value["action"].(string); ok {
		action = v
	}
	if v, ok := a.Value["ref"].(string); ok {
		ref = v
	}
	return action, ref
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// sdkClient is the SDK-backed Client implementation.
type sdkClient struct {
	api *lark.Client
}

func (c *sdkClient) CreateMessage(ctx context.Context, chatID, msgType, content string) (string, error) {
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType("chat_id").
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(chatID).
			MsgType(msgType).
			Content(content).
			Build()).
		Build()
	resp, err := c.api.Im.Message.Create(ctx, req)
	if err != nil {
		return "", err
	}
	if !resp.Success() {
		return "", fmt.Errorf("feishu: create message code=%d msg=%s", resp.Code, resp.Msg)
	}
	if resp.Data == nil || resp.Data.MessageId == nil {
		return "", nil
	}
	return *resp.Data.MessageId, nil
}

func (c *sdkClient) PatchMessage(ctx context.Context, messageID, content string) error {
	req := larkim.NewPatchMessageReqBuilder().
		MessageId(messageID).
		Body(larkim.NewPatchMessageReqBodyBuilder().Content(content).Build()).
		Build()
	resp, err := c.api.Im.Message.Patch(ctx, req)
	if err != nil {
		return err
	}
	if !resp.Success() {
		return fmt.Errorf("feishu: patch message code=%d msg=%s", resp.Code, resp.Msg)
	}
	return nil
}
