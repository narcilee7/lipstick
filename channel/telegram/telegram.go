// Package telegram adapts the Telegram Bot API to the channel contract.
//
// It is a translation layer and nothing else: polling, retries, rate limiting
// and HTTP framing come from github.com/go-telegram/bot. This file only decides
// which Telegram shape maps to which canonical shape, and which capability
// claims are honest for Telegram.
package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/protocol"
)

// Capabilities Telegram actually provides: bots can push without the user
// speaking first, inline keyboards carry callback data, and there is no
// store-and-forward window (messages we fail to send are gone).
func Capabilities() channel.Capabilities {
	return channel.Capabilities{
		ProactivePush:         true,
		InteractiveComponents: true,
		StoreAndForward:       false,
	}
}

// Options configure the adapter.
type Options struct {
	// Token is the bot token from @BotFather.
	Token string
	// ServerURL points at a self-hosted Bot API server. Empty means
	// api.telegram.org. Tests use it to point at a stub.
	ServerURL string
	// PollTimeout bounds long polling. Default 30s.
	PollTimeout time.Duration
	// HTTPClient overrides the transport. Optional.
	HTTPClient bot.HttpClient
	// NotAsyncHandlers serializes handler dispatch. Tests use it to keep
	// ordering deterministic; production leaves it off.
	NotAsyncHandlers bool
}

// Channel is a Telegram adapter.
type Channel struct {
	info channel.ChannelInfo
	api  *bot.Bot

	handler atomic.Pointer[channel.InboundHandler]
}

var _ channel.Channel = (*Channel)(nil)

// New builds the adapter and validates the token with getMe, so a bad token
// fails at startup instead of on the first message. Point ServerURL at a stub
// to construct without network access.
func New(opts Options) (*Channel, error) {
	if opts.Token == "" {
		return nil, errors.New("telegram: token is required")
	}
	c := &Channel{
		info: channel.ChannelInfo{
			Name:      channel.NameTelegram,
			Version:   "1",
			Transport: channel.TransportPolling,
			Caps:      Capabilities(),
		},
	}
	botOpts := []bot.Option{bot.WithDefaultHandler(c.onUpdate)}
	if opts.ServerURL != "" {
		botOpts = append(botOpts, bot.WithServerURL(opts.ServerURL))
	}
	if opts.HTTPClient != nil {
		poll := opts.PollTimeout
		if poll <= 0 {
			poll = 30 * time.Second
		}
		botOpts = append(botOpts, bot.WithHTTPClient(poll, opts.HTTPClient))
	}
	if opts.NotAsyncHandlers {
		botOpts = append(botOpts, bot.WithNotAsyncHandlers())
	}
	api, err := bot.New(opts.Token, botOpts...)
	if err != nil {
		return nil, fmt.Errorf("telegram: init: %w", err)
	}
	c.api = api
	return c, nil
}

// Info implements channel.Channel.
func (c *Channel) Info() channel.ChannelInfo { return c.info }

// Run implements channel.Channel: long polling until ctx is canceled.
func (c *Channel) Run(ctx context.Context, h channel.InboundHandler) error {
	c.handler.Store(&h)
	defer c.handler.Store(nil)
	c.api.Start(ctx)
	return ctx.Err()
}

// onUpdate translates one Telegram update into a canonical inbound message.
func (c *Channel) onUpdate(ctx context.Context, _ *bot.Bot, u *models.Update) {
	h := c.handler.Load()
	if h == nil {
		return
	}
	in, ok := InboundFromUpdate(u)
	if !ok {
		return
	}
	// Errors are the gateway's business; a dropped update is worse than a
	// logged one, and Run has no way to report asynchronously.
	_ = (*h).HandleInbound(ctx, in)
}

// Send implements channel.Channel. It edits in place when UpdateRef names a
// message and sends otherwise.
func (c *Channel) Send(ctx context.Context, out channel.Outbound) (channel.Delivery, error) {
	text := out.Text()
	markup := keyboard(out.Controls)
	chatID := chatIDFor(out)

	if out.UpdateRef != "" {
		if msgID, err := strconv.Atoi(out.UpdateRef); err == nil {
			msg, err := c.api.EditMessageText(ctx, &bot.EditMessageTextParams{
				ChatID:      chatID,
				MessageID:   msgID,
				Text:        text,
				ReplyMarkup: markup,
			})
			if err == nil {
				return deliveryOf(msg), nil
			}
			// Editing fails when the text is unchanged or the message is
			// too old; fall back to a fresh message rather than losing the
			// update.
		}
	}
	msg, err := c.api.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:      chatID,
		Text:        text,
		ReplyMarkup: markup,
	})
	if err != nil {
		return channel.Delivery{}, fmt.Errorf("telegram: send: %w", err)
	}
	return deliveryOf(msg), nil
}

// AckInteraction implements channel.Channel: an unanswered callback leaves the
// button spinning in the client.
func (c *Channel) AckInteraction(ctx context.Context, ack channel.InteractionAck) error {
	_, err := c.api.AnswerCallbackQuery(ctx, &bot.AnswerCallbackQueryParams{
		CallbackQueryID: ack.Token,
		Text:            ack.Message,
	})
	if err != nil {
		if isExpired(err) {
			return channel.ErrInteractionExpired
		}
		return fmt.Errorf("telegram: ack: %w", err)
	}
	return nil
}

// InboundFromUpdate is the whole platform→canonical translation, kept pure so
// it can be tested without a transport.
func InboundFromUpdate(u *models.Update) (channel.Inbound, bool) {
	switch {
	case u.CallbackQuery != nil:
		return inboundFromCallback(u.CallbackQuery)
	case u.Message != nil:
		return inboundFromMessage(u.Message)
	default:
		return channel.Inbound{}, false
	}
}

func inboundFromMessage(m *models.Message) (channel.Inbound, bool) {
	text := m.Text
	if text == "" {
		text = m.Caption
	}
	blocks := make([]protocol.Block, 0, 2)
	if text != "" {
		blocks = append(blocks, protocol.Block{Type: protocol.BlockText, Text: text})
	}
	switch {
	case len(m.Photo) > 0:
		largest := m.Photo[len(m.Photo)-1]
		blocks = append(blocks, protocol.Block{
			Type:     protocol.BlockImage,
			MIMEType: "image/jpeg",
			Path:     largest.FileID, // a platform handle, resolved on demand
		})
	case m.Document != nil:
		blocks = append(blocks, protocol.Block{
			Type:     protocol.BlockFileRef,
			MIMEType: m.Document.MimeType,
			Path:     m.Document.FileID,
		})
	}
	if len(blocks) == 0 {
		return channel.Inbound{}, false
	}
	in := channel.Inbound{
		MessageID:  strconv.Itoa(m.ID),
		Channel:    channel.NameTelegram,
		Surface:    surfaceOf(m.Chat),
		From:       channel.Identity{Channel: channel.NameTelegram, User: strconv.FormatInt(m.From.ID, 10)},
		Blocks:     blocks,
		ReceivedAt: time.Unix(int64(m.Date), 0),
	}
	if in.Surface.Kind == "" {
		return channel.Inbound{}, false
	}
	return in, true
}

func inboundFromCallback(q *models.CallbackQuery) (channel.Inbound, bool) {
	// The pressed message may already be gone (inaccessible); the press
	// itself is still meaningful, but without a chat we cannot route it.
	msg := q.Message.Message
	if msg == nil {
		return channel.Inbound{}, false
	}
	action, ref := DecodeCallbackData(q.Data)
	in := channel.Inbound{
		MessageID:  strconv.Itoa(msg.ID),
		Channel:    channel.NameTelegram,
		Surface:    surfaceOf(msg.Chat),
		From:       channel.Identity{Channel: channel.NameTelegram, User: strconv.FormatInt(q.From.ID, 10)},
		ReceivedAt: time.Now(),
		Interaction: &channel.Interaction{
			Token:  q.ID,
			Action: action,
			Ref:    ref,
			Data:   []byte(q.Data),
		},
	}
	if in.Surface.Kind == "" {
		return channel.Inbound{}, false
	}
	return in, true
}

func surfaceOf(c models.Chat) channel.Surface {
	switch c.Type {
	case models.ChatTypePrivate:
		return channel.Surface{Kind: channel.SurfaceDM, ID: strconv.FormatInt(c.ID, 10)}
	case models.ChatTypeGroup, models.ChatTypeSupergroup:
		return channel.Surface{Kind: channel.SurfaceGroup, ID: strconv.FormatInt(c.ID, 10)}
	default:
		return channel.Surface{Kind: channel.SurfaceGroup, ID: strconv.FormatInt(c.ID, 10)}
	}
}

// Callback data budget: Telegram caps callback_data at 64 bytes, which is why
// the wire format is "action|ref" rather than JSON.
const (
	callbackSep     = "|"
	maxCallbackData = 64
)

// EncodeCallbackData packs an action and its reference into callback data.
func EncodeCallbackData(action, ref string) string {
	data := action + callbackSep + ref
	if len(data) > maxCallbackData {
		// Keep the action intact; the action id is what the gateway
		// dispatches on. Truncated refs simply fail to match and are
		// reported as expired instead of mis-resolving.
		data = data[:maxCallbackData]
	}
	return data
}

// DecodeCallbackData unpacks callback data. Unknown shapes yield empty fields.
func DecodeCallbackData(data string) (action, ref string) {
	action, ref, ok := strings.Cut(data, callbackSep)
	if !ok {
		return data, ""
	}
	return action, ref
}

func keyboard(controls []channel.Control) models.ReplyMarkup {
	if len(controls) == 0 {
		return nil
	}
	row := make([]models.InlineKeyboardButton, 0, len(controls))
	for _, ctrl := range controls {
		row = append(row, models.InlineKeyboardButton{
			Text:         ctrl.Label,
			CallbackData: EncodeCallbackData(ctrl.Action, ctrl.Ref),
		})
	}
	return &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{row}}
}

func chatIDFor(out channel.Outbound) int64 {
	chatID, err := strconv.ParseInt(out.Surface.ID, 10, 64)
	if err != nil {
		return 0
	}
	return chatID
}

func deliveryOf(m *models.Message) channel.Delivery {
	if m == nil {
		return channel.Delivery{Mode: channel.Delivered}
	}
	return channel.Delivery{MessageID: strconv.Itoa(m.ID), Mode: channel.Delivered}
}

// isExpired recognizes Telegram's answers to a callback that can no longer be
// acknowledged, which map onto channel.ErrInteractionExpired.
func isExpired(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "query is too old") ||
		strings.Contains(msg, "query id is invalid") ||
		strings.Contains(msg, "message is not modified")
}
