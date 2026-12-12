package httpapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/gateway/httpapi"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/mem"
)

type sink struct {
	mu    sync.Mutex
	turns []protocol.Input
}

func (s *sink) Accept(_ context.Context, _ string, in protocol.Input) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns = append(s.turns, in)
	return nil
}

type approver struct {
	mu       sync.Mutex
	decision protocol.ApprovalDecision
	ref      string
}

func (a *approver) Resolve(_ context.Context, _, approvalID string, d protocol.ApprovalDecision, _ string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.decision, a.ref = d, approvalID
	return nil
}

type fixture struct {
	store    *mem.Store
	events   *mem.EventLog
	sink     *sink
	approver *approver
	feed     chan protocol.Event
	srv      *httpapi.Server
}

func newFixture(t *testing.T, token string) *fixture {
	t.Helper()
	f := &fixture{
		store:    mem.NewStore(),
		events:   mem.NewEventLog(),
		sink:     &sink{},
		approver: &approver{},
		feed:     make(chan protocol.Event, 8),
	}
	srv, err := httpapi.New(httpapi.Config{
		Store:    f.store,
		EventLog: f.events,
		Sink:     f.sink,
		Approver: f.approver,
		Subscribe: func(string) (<-chan protocol.Event, func(), error) {
			return f.feed, func() {}, nil
		},
		Token:     token,
		Heartbeat: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.srv = srv
	return f
}

func do(t *testing.T, srv http.Handler, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rd *strings.Reader
	if body == "" {
		rd = strings.NewReader("")
	} else {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	return rr
}

func sessionRec(id string, now time.Time) storage.SessionRecord {
	return storage.SessionRecord{ID: id, AgentInstanceID: "main", Name: "main::http", CreatedAt: now, UpdatedAt: now}
}

func TestTokenAndLoopbackGuard(t *testing.T) {
	// No token: a non-loopback client is refused.
	f := newFixture(t, "")
	if rr := do(t, f.srv.Handler(), "", http.MethodGet, "/healthz", ""); rr.Code != http.StatusForbidden {
		t.Fatalf("non-loopback without token = %d, want 403", rr.Code)
	}

	// With a token, the header is required and sufficient.
	f = newFixture(t, "secret")
	if rr := do(t, f.srv.Handler(), "", http.MethodGet, "/healthz", ""); rr.Code != http.StatusUnauthorized {
		t.Fatalf("missing token = %d, want 401", rr.Code)
	}
	if rr := do(t, f.srv.Handler(), "secret", http.MethodGet, "/healthz", ""); rr.Code != http.StatusOK {
		t.Fatalf("valid token = %d, want 200", rr.Code)
	}

	// A public bind without a token is refused before listening.
	open := newFixture(t, "")
	if _, err := open.srv.Listen("0.0.0.0:0"); err == nil {
		t.Fatal("public bind without token was accepted")
	}
}

func TestSessionListAndInboundMessage(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "t")
	now := time.Now()
	if err := f.store.Sessions().Upsert(ctx, sessionRec("s1", now)); err != nil {
		t.Fatal(err)
	}

	rr := do(t, f.srv.Handler(), "t", http.MethodGet, "/api/sessions?agent=main", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rr.Code, rr.Body)
	}
	var list []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0]["id"] != "s1" {
		t.Fatalf("list = %v", list)
	}

	rr = do(t, f.srv.Handler(), "t", http.MethodPost, "/api/sessions/s1/messages", `{"text":"hello http"}`)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("message = %d: %s", rr.Code, rr.Body)
	}
	if len(f.sink.turns) != 1 || f.sink.turns[0].Messages[0].Content[0].Text != "hello http" {
		t.Fatalf("turns = %+v", f.sink.turns)
	}

	rr = do(t, f.srv.Handler(), "t", http.MethodPost, "/api/sessions/s1/messages", `{"text":"  "}`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("empty text = %d, want 400", rr.Code)
	}
}

func TestApprovalDecision(t *testing.T) {
	f := newFixture(t, "t")
	rr := do(t, f.srv.Handler(), "t", http.MethodPost, "/api/sessions/s1/approvals/ap-1", `{"decision":"allow_session","reason":"looks safe"}`)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("approval = %d: %s", rr.Code, rr.Body)
	}
	if f.approver.ref != "ap-1" || f.approver.decision != protocol.DecisionAllowSession {
		t.Fatalf("approver = %+v", f.approver)
	}
	rr = do(t, f.srv.Handler(), "t", http.MethodPost, "/api/sessions/s1/approvals/ap-1", `{"decision":"maybe"}`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid decision = %d, want 400", rr.Code)
	}
}

func TestEventReplayAndSSE(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "t")
	seq, err := f.events.Append(ctx, "s1", protocol.Event{
		Type: protocol.EventAgentMessage, SessionID: "s1",
		Payload: &protocol.AgentMessagePayload{Text: "replayed answer"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Replay only.
	rr := do(t, f.srv.Handler(), "t", http.MethodGet, "/api/sessions/s1/events?from=0", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("events = %d: %s", rr.Code, rr.Body)
	}
	var replay []protocol.Event
	if err := json.Unmarshal(rr.Body.Bytes(), &replay); err != nil {
		t.Fatal(err)
	}
	if len(replay) != 1 || replay[0].Type != protocol.EventAgentMessage {
		t.Fatalf("replay = %+v", replay)
	}

	// Replay then live over SSE.
	srv := httptest.NewServer(f.srv.Handler())
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/sessions/s1/events?from=0&follow=1", nil)
	req.Header.Set("Authorization", "Bearer t")
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(reqCtx))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sse status = %d", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	first := readSSEData(t, reader)
	if !strings.Contains(first, "replayed answer") {
		t.Fatalf("first frame = %q", first)
	}

	// A live event arrives after the replay; the cursor must not duplicate the
	// replayed one if it is ever re-published.
	f.feed <- protocol.Event{Seq: &seq, Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "duplicate"}}
	f.feed <- protocol.Event{Type: protocol.EventTextDelta, Payload: protocol.TextDeltaPayload{Delta: "live delta"}}
	second := readSSEData(t, reader)
	if !strings.Contains(second, "live delta") {
		t.Fatalf("second frame = %q", second)
	}
}

type memCtl struct {
	text string
	n    int
}

func (m *memCtl) Read(context.Context) (string, error) { return m.text, nil }
func (m *memCtl) Correct(_ context.Context, text string) error {
	m.text = text
	return nil
}
func (m *memCtl) Forget(_ context.Context, query string) (int, error) {
	if strings.Contains(m.text, query) {
		m.text = ""
		m.n = 1
		return 1, nil
	}
	return 0, nil
}

func TestHTTPMemoryReadCorrectForget(t *testing.T) {
	mem := &memCtl{text: "swordfish"}
	f := newFixture(t, "")
	srv, err := httpapi.New(httpapi.Config{
		Store: f.store, EventLog: f.events, Sink: f.sink, Approver: f.approver, Memory: mem,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/memory", nil)
	req.RemoteAddr = "127.0.0.1:1"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "swordfish") {
		t.Fatalf("get %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPut, "/api/memory", strings.NewReader(`{"text":"likes tea"}`))
	req.RemoteAddr = "127.0.0.1:1"
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || mem.text != "likes tea" {
		t.Fatalf("put %d text=%q", rec.Code, mem.text)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/memory/forget", strings.NewReader(`{"contains":"tea"}`))
	req.RemoteAddr = "127.0.0.1:1"
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || mem.n != 1 || mem.text != "" {
		t.Fatalf("forget %d body=%s text=%q n=%d", rec.Code, rec.Body.String(), mem.text, mem.n)
	}
}

func readSSEData(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	deadline := time.After(5 * time.Second)
	done := make(chan string, 1)
	go func() {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				done <- ""
				return
			}
			if strings.HasPrefix(line, "data: ") {
				done <- strings.TrimPrefix(line, "data: ")
				return
			}
		}
	}()
	select {
	case data := <-done:
		if data == "" {
			t.Fatal("stream ended before a data frame")
		}
		return data
	case <-deadline:
		t.Fatal("timed out waiting for an SSE frame")
		return ""
	}
}
