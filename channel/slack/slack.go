// Package slack adapts Slack socket mode to the channel contract.
//
// Socket mode is the self-hosted shape: the daemon dials Slack, so the
// machine does not need a public callback URL. Buttons are left to the
// text approval grammar; this adapter pushes text and nothing richer.
package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/protocol"
)

// Capabilities Slack socket mode provides here: the bot can post without
// waiting for the user. Interactive components are not claimed; approvals
// degrade to the text grammar.
func Capabilities() channel.Capabilities {
	return channel.Capabilities{ProactivePush: true}
}

// Socket is the frame transport. Production uses a websocket; tests inject one.
type Socket interface {
	ReadJSON(ctx context.Context, v any) error
	WriteJSON(ctx context.Context, v any) error
	Close() error
}

// Options configure the adapter.
type Options struct {
	// BotToken posts messages (xoxb-).
	BotToken string
	// AppToken opens the socket (xapp-).
	AppToken string
	// API is the Slack Web API root. Empty means https://slack.com/api.
	API string
	// HTTP is the client. Empty means http.DefaultClient.
	HTTP *http.Client
	// Dial opens the socket URL Slack returned. Empty dials a websocket.
	Dial func(ctx context.Context, url string) (Socket, error)
	// Inject skips socket-mode setup and reads this socket. Tests use it.
	Inject Socket
}

// Channel is one Slack adapter.
type Channel struct {
	opts Options
	mu   sync.Mutex
	sent []channel.Outbound
}

// New validates the tokens.
func New(opts Options) (*Channel, error) {
	if strings.TrimSpace(opts.BotToken) == "" || strings.TrimSpace(opts.AppToken) == "" {
		return nil, errors.New("slack: bot token and app token are required")
	}
	if opts.API == "" {
		opts.API = "https://slack.com/api"
	}
	if opts.HTTP == nil {
		opts.HTTP = http.DefaultClient
	}
	if opts.Dial == nil {
		opts.Dial = dialWebsocket
	}
	return &Channel{opts: opts}, nil
}

func (c *Channel) Info() channel.ChannelInfo {
	return channel.ChannelInfo{
		Name: channel.NameSlack, Version: "1", Transport: channel.TransportLongConnection, Caps: Capabilities(),
	}
}

func (c *Channel) Run(ctx context.Context, h channel.InboundHandler) error {
	sock := c.opts.Inject
	if sock == nil {
		url, err := c.openSocket(ctx)
		if err != nil {
			return err
		}
		sock, err = c.opts.Dial(ctx, url)
		if err != nil {
			return err
		}
	}
	defer sock.Close()
	for {
		if ctx.Err() != nil {
			return nil
		}
		var frame map[string]json.RawMessage
		if err := sock.ReadJSON(ctx, &frame); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		var kind string
		_ = json.Unmarshal(frame["type"], &kind)
		if kind == "hello" || kind == "" {
			continue
		}
		if kind != "events_api" {
			continue
		}
		var envelopeID string
		_ = json.Unmarshal(frame["envelope_id"], &envelopeID)
		if envelopeID != "" {
			_ = sock.WriteJSON(ctx, map[string]string{"envelope_id": envelopeID})
		}
		var payload struct {
			Event struct {
				Type    string `json:"type"`
				User    string `json:"user"`
				Text    string `json:"text"`
				Channel string `json:"channel"`
				TS      string `json:"ts"`
				BotID   string `json:"bot_id"`
			} `json:"event"`
		}
		if json.Unmarshal(frame["payload"], &payload) != nil {
			continue
		}
		ev := payload.Event
		if ev.Type != "message" || ev.BotID != "" || strings.TrimSpace(ev.Text) == "" || ev.User == "" {
			continue
		}
		in := channel.Inbound{
			MessageID: ev.TS,
			Channel:   channel.NameSlack,
			Surface:   channel.Surface{Kind: channel.SurfaceDM, ID: ev.Channel},
			From:      channel.Identity{Channel: channel.NameSlack, User: ev.User},
			Blocks:    []protocol.Block{{Type: protocol.BlockText, Text: ev.Text}},
		}
		if err := h.HandleInbound(ctx, in); err != nil && ctx.Err() != nil {
			return nil
		}
	}
}

func (c *Channel) Send(ctx context.Context, out channel.Outbound) (channel.Delivery, error) {
	body, _ := json.Marshal(map[string]string{
		"channel": out.Surface.ID,
		"text":    out.Text(),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.opts.API, "/")+"/chat.postMessage", bytes.NewReader(body))
	if err != nil {
		return channel.Delivery{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.opts.BotToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.opts.HTTP.Do(req)
	if err != nil {
		return channel.Delivery{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return channel.Delivery{}, fmt.Errorf("slack: post: %s", resp.Status)
	}
	var got struct {
		OK bool `json:"ok"`
	}
	if json.Unmarshal(raw, &got) != nil || !got.OK {
		return channel.Delivery{}, fmt.Errorf("slack: post rejected")
	}
	recorded := out
	recorded.Controls = nil
	c.mu.Lock()
	c.sent = append(c.sent, recorded)
	c.mu.Unlock()
	return channel.Delivery{Mode: channel.Delivered}, nil
}

func (c *Channel) AckInteraction(context.Context, channel.InteractionAck) error {
	return channel.ErrInteractionExpired
}

// Sent is the outbound record tests read.
func (c *Channel) Sent() []channel.Outbound {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]channel.Outbound, len(c.sent))
	copy(out, c.sent)
	return out
}

func (c *Channel) openSocket(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.opts.API, "/")+"/apps.connections.open", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.opts.AppToken)
	resp, err := c.opts.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var got struct {
		OK  bool   `json:"ok"`
		URL string `json:"url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		return "", err
	}
	if !got.OK || got.URL == "" {
		return "", errors.New("slack: socket mode did not return a url")
	}
	return got.URL, nil
}

type wsSocket struct{ conn *websocket.Conn }

func dialWebsocket(ctx context.Context, url string) (Socket, error) {
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, url, nil)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		return nil, err
	}
	return wsSocket{conn: conn}, nil
}

func (s wsSocket) ReadJSON(ctx context.Context, v any) error {
	_ = s.conn.SetReadDeadline(socketDeadline(ctx))
	return s.conn.ReadJSON(v)
}
func (s wsSocket) WriteJSON(ctx context.Context, v any) error {
	_ = s.conn.SetWriteDeadline(socketDeadline(ctx))
	return s.conn.WriteJSON(v)
}
func (s wsSocket) Close() error { return s.conn.Close() }

func socketDeadline(ctx context.Context) time.Time {
	if dl, ok := ctx.Deadline(); ok {
		return dl
	}
	return time.Now().Add(time.Minute)
}
