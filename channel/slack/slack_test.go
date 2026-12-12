package slack_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/channel/conformance"
	"github.com/lipstick-dev/lipstick/channel/slack"
)

type feedSocket struct {
	ch chan []byte
}

func (s *feedSocket) ReadJSON(ctx context.Context, v any) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case b := <-s.ch:
		return json.Unmarshal(b, v)
	}
}
func (s *feedSocket) WriteJSON(context.Context, any) error { return nil }
func (s *feedSocket) Close() error                         { return nil }

type harness struct {
	ch   *slack.Channel
	feed *feedSocket
}

func (h harness) Deliver(t *testing.T, in channel.Inbound) error {
	t.Helper()
	frame := map[string]any{
		"type":        "events_api",
		"envelope_id": "e1",
		"payload": map[string]any{
			"event": map[string]any{
				"type": "message", "user": in.From.User, "text": in.Text(),
				"channel": in.Surface.ID, "ts": "1.0",
			},
		},
	}
	b, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	h.feed.ch <- b
	return nil
}

func (h harness) Sent(t *testing.T) []channel.Outbound {
	t.Helper()
	return h.ch.Sent()
}

func (h harness) AllowInteraction(*testing.T, string) {}

func TestSlackConformance(t *testing.T) {
	conformance.RunChannelSuite(t, func(t *testing.T) (channel.Channel, conformance.Harness) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": "wss://example", "ts": "1"})
		}))
		t.Cleanup(api.Close)
		feed := &feedSocket{ch: make(chan []byte, 4)}
		ch, err := slack.New(slack.Options{
			BotToken: "xoxb-test", AppToken: "xapp-test", API: api.URL, Inject: feed,
		})
		if err != nil {
			t.Fatal(err)
		}
		return ch, harness{ch: ch, feed: feed}
	})
}
