package feishu_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/channel/feishu"
	"github.com/lipstick-dev/lipstick/protocol"
)

// fakeClient replaces the SDK client so the adapter's contract behavior is
// tested without Feishu: no app credentials, no network.
type fakeClient struct {
	created  []createdMsg
	patched  []patchedMsg
	failWith error
}

type createdMsg struct{ chatID, msgType, content string }
type patchedMsg struct{ messageID, content string }

func (f *fakeClient) CreateMessage(_ context.Context, chatID, msgType, content string) (string, error) {
	if f.failWith != nil {
		return "", f.failWith
	}
	f.created = append(f.created, createdMsg{chatID, msgType, content})
	return "om_created", nil
}

func (f *fakeClient) PatchMessage(_ context.Context, messageID, content string) error {
	if f.failWith != nil {
		return f.failWith
	}
	f.patched = append(f.patched, patchedMsg{messageID, content})
	return nil
}

func newAdapter(t *testing.T, client feishu.Client) *feishu.Channel {
	t.Helper()
	ch, err := feishu.New(feishu.Options{
		NewClient: func() (feishu.Client, error) { return client, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func TestCapabilitiesAreHonest(t *testing.T) {
	ch := newAdapter(t, &fakeClient{})
	info := ch.Info()
	if info.Name != channel.NameFeishu {
		t.Fatalf("name = %q", info.Name)
	}
	if info.Transport != channel.TransportLongConnection {
		t.Fatalf("transport = %q, want long connection (no public callback URL)", info.Transport)
	}
	if !info.Caps.ProactivePush || !info.Caps.InteractiveComponents || info.Caps.StoreAndForward {
		t.Fatalf("caps = %+v", info.Caps)
	}
}

func TestMessageEventBecomesInbound(t *testing.T) {
	var ev larkim.P2MessageReceiveV1
	raw := `{
		"schema": "2.0",
		"header": {"event_id": "e1", "event_type": "im.message.receive_v1"},
		"event": {
			"sender": {"sender_id": {"open_id": "ou_abc", "union_id": "on_x"}, "sender_type": "user"},
			"message": {
				"message_id": "om_1",
				"chat_id": "oc_chat",
				"chat_type": "p2p",
				"message_type": "text",
				"content": "{\"text\":\"hello bot\"}"
			}
		}
	}`
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	in, ok := feishu.InboundFromMessage(&ev)
	if !ok {
		t.Fatal("message event dropped")
	}
	if in.Text() != "hello bot" {
		t.Fatalf("text = %q", in.Text())
	}
	if in.From.User != "ou_abc" {
		t.Fatalf("from = %+v", in.From)
	}
	if in.Surface.ID != "oc_chat" {
		t.Fatalf("surface = %+v", in.Surface)
	}
	if in.MessageID != "om_1" {
		t.Fatalf("message id = %q", in.MessageID)
	}
}

// Card callbacks carry no chat type, so the surface kind must not depend on it
// or a button press would derive a different session key than the message.
func TestCardSurfaceKindMatchesMessageSurface(t *testing.T) {
	var msg larkim.P2MessageReceiveV1
	if err := json.Unmarshal([]byte(`{
		"event": {
			"sender": {"sender_id": {"open_id": "ou_abc"}},
			"message": {"message_id": "om_1", "chat_id": "oc_chat", "chat_type": "p2p",
				"message_type": "text", "content": "{\"text\":\"hi\"}"}
		}
	}`), &msg); err != nil {
		t.Fatal(err)
	}
	var card callback.CardActionTriggerEvent
	if err := json.Unmarshal([]byte(`{
		"event": {
			"operator": {"open_id": "ou_abc"},
			"action": {"value": {"action": "approval:allow", "ref": "ap-1"}, "tag": "button"},
			"context": {"open_chat_id": "oc_chat", "open_message_id": "om_1"}
		}
	}`), &card); err != nil {
		t.Fatal(err)
	}

	fromMsg, ok := feishu.InboundFromMessage(&msg)
	if !ok {
		t.Fatal("message dropped")
	}
	fromCard, ok := feishu.InboundFromCardAction(&card)
	if !ok {
		t.Fatal("card action dropped")
	}
	if fromMsg.Surface != fromCard.Surface {
		t.Fatalf("surface mismatch: message %+v vs card %+v", fromMsg.Surface, fromCard.Surface)
	}
	if fromCard.Interaction == nil || fromCard.Interaction.Action != "approval:allow" || fromCard.Interaction.Ref != "ap-1" {
		t.Fatalf("interaction = %+v", fromCard.Interaction)
	}
	if fromCard.From.User != "ou_abc" {
		t.Fatalf("operator = %+v", fromCard.From)
	}
}

func TestSendTextUsesTextMessageType(t *testing.T) {
	client := &fakeClient{}
	ch := newAdapter(t, client)
	d, err := ch.Send(context.Background(), channel.Outbound{
		Surface: channel.Surface{Kind: channel.SurfaceDM, ID: "oc_chat"},
		Blocks:  []protocol.Block{{Type: protocol.BlockText, Text: "done"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.MessageID != "om_created" || d.Mode != channel.Delivered {
		t.Fatalf("delivery = %+v", d)
	}
	if len(client.created) != 1 {
		t.Fatalf("created = %d", len(client.created))
	}
	got := client.created[0]
	if got.chatID != "oc_chat" || got.msgType != "text" {
		t.Fatalf("message = %+v", got)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(got.content), &payload); err != nil {
		t.Fatalf("content %q: %v", got.content, err)
	}
	if payload["text"] != "done" {
		t.Fatalf("text payload = %v", payload)
	}
}

func TestSendControlsBuildCard(t *testing.T) {
	client := &fakeClient{}
	ch := newAdapter(t, client)
	if _, err := ch.Send(context.Background(), channel.Outbound{
		Surface: channel.Surface{Kind: channel.SurfaceGroup, ID: "oc_chat"},
		Blocks:  []protocol.Block{{Type: protocol.BlockText, Text: "rm -rf?"}},
		Controls: []channel.Control{
			{Action: "approval:allow", Label: "Allow", Ref: "ap-1", Style: channel.StylePrimary},
			{Action: "approval:deny", Label: "Deny", Ref: "ap-1", Style: channel.StyleDanger},
		},
	}); err != nil {
		t.Fatal(err)
	}
	got := client.created[0]
	if got.msgType != "interactive" {
		t.Fatalf("msg_type = %q, want interactive", got.msgType)
	}
	var card map[string]any
	if err := json.Unmarshal([]byte(got.content), &card); err != nil {
		t.Fatalf("card %q: %v", got.content, err)
	}
	if !strings.Contains(got.content, `"action":"approval:allow"`) || !strings.Contains(got.content, `"ref":"ap-1"`) {
		t.Fatalf("card lacks canonical action values: %s", got.content)
	}
}

func TestSendWithUpdateRefPatchesCard(t *testing.T) {
	client := &fakeClient{}
	ch := newAdapter(t, client)
	if _, err := ch.Send(context.Background(), channel.Outbound{
		Surface:   channel.Surface{Kind: channel.SurfaceGroup, ID: "oc_chat"},
		Blocks:    []protocol.Block{{Type: protocol.BlockText, Text: "Approved ap-1"}},
		Controls:  []channel.Control{{Action: "approval:allow", Label: "Allow", Ref: "ap-1"}},
		UpdateRef: "om_existing",
	}); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 0 {
		t.Fatalf("created %d new messages, want 0", len(client.created))
	}
	if len(client.patched) != 1 || client.patched[0].messageID != "om_existing" {
		t.Fatalf("patched = %+v", client.patched)
	}
}

func TestSendFailureSurfaces(t *testing.T) {
	client := &fakeClient{failWith: errors.New("tenant token expired")}
	ch := newAdapter(t, client)
	_, err := ch.Send(context.Background(), channel.Outbound{
		Surface: channel.Surface{Kind: channel.SurfaceDM, ID: "oc_chat"},
		Blocks:  []protocol.Block{{Type: protocol.BlockText, Text: "x"}},
	})
	if err == nil {
		t.Fatal("send error swallowed")
	}
}

// Feishu answers card callbacks inside the HTTP response, which the SDK sends.
// There is no separate acknowledge call, so the adapter must not invent one.
func TestAckIsNoop(t *testing.T) {
	ch := newAdapter(t, &fakeClient{})
	if err := ch.AckInteraction(context.Background(), channel.InteractionAck{Token: "ignored"}); err != nil {
		t.Fatalf("ack = %v, want nil", err)
	}
}
