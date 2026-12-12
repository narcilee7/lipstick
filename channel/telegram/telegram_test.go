package telegram_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-telegram/bot/models"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/channel/telegram"
	"github.com/lipstick-dev/lipstick/protocol"
)

// stubAPI is a minimal Bot API server: it records requests and replays canned
// responses, so the adapter is exercised over real HTTP without Telegram.
type stubAPI struct {
	mu       sync.Mutex
	requests []recorded
	updates  []string // JSON update objects, served in order
	sent     int
}

type recorded struct {
	method string
	body   map[string]any
}

func (s *stubAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	body := map[string]any{}
	if ct := r.Header.Get("Content-Type"); strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(1 << 20); err == nil && r.MultipartForm != nil {
			for k, v := range r.MultipartForm.Value {
				if len(v) > 0 {
					body[k] = v[0]
				}
			}
		}
	} else if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	s.mu.Lock()
	s.requests = append(s.requests, recorded{method: method, body: body})
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	switch method {
	case "getUpdates":
		s.mu.Lock()
		batch := s.updates
		s.updates = nil
		s.mu.Unlock()
		fmt.Fprintf(w, `{"ok":true,"result":[%s]}`, strings.Join(batch, ","))
	case "sendMessage", "editMessageText":
		s.mu.Lock()
		s.sent++
		id := s.sent
		s.mu.Unlock()
		fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d,"date":1700000000,"chat":{"id":42,"type":"private"},"text":"ok"}}`, id)
	case "getMe":
		fmt.Fprint(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"lipstick","username":"lipstick_bot","can_join_groups":true,"can_read_all_group_messages":false,"supports_inline_queries":false}}`)
	case "answerCallbackQuery":
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	default:
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	}
}

func (s *stubAPI) calls() []recorded {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]recorded, len(s.requests))
	copy(out, s.requests)
	return out
}

func (s *stubAPI) lastCall(method string) (recorded, bool) {
	calls := s.calls()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].method == method {
			return calls[i], true
		}
	}
	return recorded{}, false
}

func newAdapter(t *testing.T, stub *stubAPI) *telegram.Channel {
	t.Helper()
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	ch, err := telegram.New(telegram.Options{
		Token:            "123:test",
		ServerURL:        srv.URL,
		PollTimeout:      50 * time.Millisecond,
		NotAsyncHandlers: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func TestCapabilitiesAreHonest(t *testing.T) {
	ch := newAdapter(t, &stubAPI{})
	info := ch.Info()
	if info.Name != channel.NameTelegram || info.Transport != channel.TransportPolling {
		t.Fatalf("info = %+v", info)
	}
	if !info.Caps.ProactivePush || !info.Caps.InteractiveComponents || info.Caps.StoreAndForward {
		t.Fatalf("caps = %+v", info.Caps)
	}
}

func TestSendBuildsInlineKeyboard(t *testing.T) {
	stub := &stubAPI{}
	ch := newAdapter(t, stub)
	d, err := ch.Send(context.Background(), channel.Outbound{
		Surface: channel.Surface{Kind: channel.SurfaceDM, ID: "42"},
		Blocks:  []protocol.Block{{Type: protocol.BlockText, Text: "rm -rf?"}},
		Controls: []channel.Control{
			{Action: "approval:allow", Label: "Allow", Ref: "ap-1"},
			{Action: "approval:deny", Label: "Deny", Ref: "ap-1"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.MessageID != "1" || d.Mode != channel.Delivered {
		t.Fatalf("delivery = %+v", d)
	}
	call, ok := stub.lastCall("sendMessage")
	if !ok {
		t.Fatal("sendMessage never called")
	}
	if fmt.Sprint(call.body["chat_id"]) != "42" || call.body["text"] != "rm -rf?" {
		t.Fatalf("body = %v", call.body)
	}
	var markup struct {
		InlineKeyboard [][]struct {
			Text         string `json:"text"`
			CallbackData string `json:"callback_data"`
		} `json:"inline_keyboard"`
	}
	raw, ok := call.body["reply_markup"].(string)
	if !ok {
		t.Fatalf("reply_markup missing: %v", call.body)
	}
	if err := json.Unmarshal([]byte(raw), &markup); err != nil {
		t.Fatalf("reply_markup = %q: %v", raw, err)
	}
	if len(markup.InlineKeyboard) != 1 || len(markup.InlineKeyboard[0]) != 2 {
		t.Fatalf("keyboard = %+v", markup.InlineKeyboard)
	}
	if markup.InlineKeyboard[0][0].Text != "Allow" || markup.InlineKeyboard[0][0].CallbackData != "approval:allow|ap-1" {
		t.Fatalf("button = %+v", markup.InlineKeyboard[0][0])
	}
}

func TestSendWithoutControlsOmitsKeyboard(t *testing.T) {
	stub := &stubAPI{}
	ch := newAdapter(t, stub)
	if _, err := ch.Send(context.Background(), channel.Outbound{
		Surface: channel.Surface{Kind: channel.SurfaceDM, ID: "42"},
		Blocks:  []protocol.Block{{Type: protocol.BlockText, Text: "hi"}},
	}); err != nil {
		t.Fatal(err)
	}
	call, _ := stub.lastCall("sendMessage")
	if _, ok := call.body["reply_markup"]; ok {
		t.Fatalf("unexpected reply_markup: %v", call.body)
	}
}

func TestSendWithUpdateRefEditsInPlace(t *testing.T) {
	stub := &stubAPI{}
	ch := newAdapter(t, stub)
	if _, err := ch.Send(context.Background(), channel.Outbound{
		Surface:   channel.Surface{Kind: channel.SurfaceDM, ID: "42"},
		Blocks:    []protocol.Block{{Type: protocol.BlockText, Text: "Approved ap-1"}},
		UpdateRef: "17",
	}); err != nil {
		t.Fatal(err)
	}
	call, ok := stub.lastCall("editMessageText")
	if !ok {
		t.Fatal("editMessageText never called")
	}
	if fmt.Sprint(call.body["message_id"]) != "17" {
		t.Fatalf("message_id = %v", call.body["message_id"])
	}
}

func TestAckAnswersCallbackQuery(t *testing.T) {
	stub := &stubAPI{}
	ch := newAdapter(t, stub)
	if err := ch.AckInteraction(context.Background(), channel.InteractionAck{
		Token: "cbq-9", Action: "approval:allow", Message: "Approved",
	}); err != nil {
		t.Fatal(err)
	}
	call, ok := stub.lastCall("answerCallbackQuery")
	if !ok {
		t.Fatal("answerCallbackQuery never called")
	}
	if call.body["callback_query_id"] != "cbq-9" || call.body["text"] != "Approved" {
		t.Fatalf("body = %v", call.body)
	}
}

func TestRunTranslatesPolledUpdates(t *testing.T) {
	stub := &stubAPI{updates: []string{`{
		"update_id": 1,
		"message": {
			"message_id": 11,
			"date": 1700000000,
			"chat": {"id": 42, "type": "private"},
			"from": {"id": 42, "is_bot": false, "first_name": "A"},
			"text": "hello"
		}
	}`}}
	ch := newAdapter(t, stub)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan channel.Inbound, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ch.Run(ctx, channel.InboundHandlerFunc(func(_ context.Context, in channel.Inbound) error {
			select {
			case got <- in:
			default:
			}
			return nil
		}))
	}()

	select {
	case in := <-got:
		if in.Text() != "hello" {
			t.Fatalf("text = %q", in.Text())
		}
		if in.From.User != "42" || in.Surface.Kind != channel.SurfaceDM || in.Surface.ID != "42" {
			t.Fatalf("identity/surface = %+v %+v", in.From, in.Surface)
		}
		if in.Interaction != nil {
			t.Fatal("plain message reported as interaction")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("update never reached the handler")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestCallbackQueryBecomesInteraction(t *testing.T) {
	in, ok := telegram.InboundFromUpdate(callbackUpdate())
	if !ok {
		t.Fatal("callback update dropped")
	}
	if in.Interaction == nil {
		t.Fatal("interaction missing")
	}
	if in.Interaction.Action != "approval:allow" || in.Interaction.Ref != "ap-1" {
		t.Fatalf("interaction = %+v", *in.Interaction)
	}
	if in.Interaction.Token != "cbq-7" {
		t.Fatalf("token = %q", in.Interaction.Token)
	}
	if in.Surface.Kind != channel.SurfaceGroup {
		t.Fatalf("group surface = %+v", in.Surface)
	}
}

func TestEncodeCallbackDataFitsTelegramBudget(t *testing.T) {
	long := strings.Repeat("x", 80)
	data := telegram.EncodeCallbackData("approval:allow", long)
	if len(data) > 64 {
		t.Fatalf("callback data is %d bytes, Telegram caps at 64", len(data))
	}
	action, _ := telegram.DecodeCallbackData(data)
	if action != "approval:allow" {
		t.Fatalf("action = %q", action)
	}
}

// callbackUpdate is a Telegram button press in a group chat.
func callbackUpdate() *models.Update {
	var u models.Update
	raw := `{
		"update_id": 2,
		"callback_query": {
			"id": "cbq-7",
			"from": {"id": 42, "is_bot": false, "first_name": "A"},
			"message": {
				"message_id": 11,
				"date": 1700000000,
				"chat": {"id": -100, "type": "supergroup"},
				"text": "rm -rf?"
			},
			"data": "approval:allow|ap-1"
		}
	}`
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		panic(err)
	}
	return &u
}
