// Package httpapi is the gateway's HTTP face: status, event replay/streaming,
// sending a turn, and answering an approval.
//
// It is a transport, not a second brain. Routing, identity and policy live in
// the gateway; session composition lives in the pipeline. This package maps
// HTTP onto the narrow ports it is given (Sink, Approver, Store, EventLog,
// Subscribe) and keeps SSE framing out of everything else.
//
// Safety default: with no token configured the listener only answers loopback
// clients. A public bind without a token is refused at construction.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/lipstick-dev/lipstick/gateway"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage"
)

// Config is the HTTP face's dependencies.
type Config struct {
	// Store lists sessions and approvals' owner records. Required.
	Store storage.Store
	// EventLog provides durable replay. Required for the events endpoint.
	EventLog storage.EventLog
	// Sink accepts turns. Required.
	Sink gateway.Sink
	// Approver answers approvals. Optional; without it the endpoint 503s.
	Approver gateway.Approver
	// Subscribe returns the live stream for a session and a release function.
	// Nil means SSE is unavailable (replay still works).
	Subscribe func(sessionID string) (<-chan protocol.Event, func(), error)
	// Token, when set, is required as a bearer token. When empty only loopback
	// clients may connect.
	Token string
	// Addr is used by Serve. Listen uses the same value when non-empty.
	Addr string
	// Heartbeat is the SSE keepalive interval. Default 15s.
	Heartbeat time.Duration
	// Memory is the owner's control of long-term memory. Nil answers the
	// memory routes with 404.
	Memory gateway.Memory
	// Status is the owner's view of working, blocked, and idle. Nil answers
	// the status routes with 404.
	Status func(context.Context) (gateway.Activity, error)
	// Agents lists the named instances this process is hosting.
	Agents []string
}

// Server serves the HTTP face.
type Server struct {
	cfg Config
}

// New validates the configuration.
func New(cfg Config) (*Server, error) {
	if cfg.Store == nil {
		return nil, errors.New("httpapi: Store is required")
	}
	if cfg.Sink == nil {
		return nil, errors.New("httpapi: Sink is required")
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 15 * time.Second
	}
	return &Server{cfg: cfg}, nil
}

// Handler builds the router.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /{$}", s.console)
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/agents", s.agents)
	mux.HandleFunc("GET /api/sessions", s.listSessions)
	mux.HandleFunc("GET /api/sessions/{id}/events", s.events)
	mux.HandleFunc("POST /api/sessions/{id}/messages", s.message)
	mux.HandleFunc("POST /api/sessions/{id}/approvals/{approvalID}", s.approval)
	mux.HandleFunc("GET /api/memory", s.getMemory)
	mux.HandleFunc("PUT /api/memory", s.putMemory)
	mux.HandleFunc("POST /api/memory/forget", s.forgetMemory)
	return s.guard(mux)
}

// Listen binds the address synchronously so a port conflict fails at startup
// instead of disappearing into a goroutine.
func (s *Server) Listen(addr string) (net.Listener, error) {
	if addr == "" {
		return nil, errors.New("httpapi: address is required")
	}
	if s.cfg.Token == "" && !isLoopbackAddr(addr) {
		return nil, fmt.Errorf("httpapi: refusing to bind %s without a token (loopback only)", addr)
	}
	return net.Listen("tcp", addr)
}

// ServeListener serves until ctx is canceled or the listener closes.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Serve binds and serves (convenience for tests and callers that do not need
// the listener).
func (s *Server) Serve(ctx context.Context, addr string) error {
	ln, err := s.Listen(addr)
	if err != nil {
		return err
	}
	return s.ServeListener(ctx, ln)
}

// guard enforces the token or the loopback default.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.Token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if got != s.cfg.Token {
				writeError(w, http.StatusUnauthorized, "missing or invalid token")
				return
			}
		} else if !isLoopbackHost(r.RemoteAddr) {
			writeError(w, http.StatusForbidden, "loopback only: configure a token to expose this endpoint")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	agent := r.URL.Query().Get("agent")
	if agent == "" {
		writeError(w, http.StatusBadRequest, "agent is required")
		return
	}
	recs, err := s.cfg.Store.Sessions().ListByInstance(r.Context(), agent)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	type session struct {
		ID        string    `json:"id"`
		Name      string    `json:"name"`
		Provider  string    `json:"provider,omitempty"`
		Model     string    `json:"model,omitempty"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	out := make([]session, 0, len(recs))
	for _, rec := range recs {
		out = append(out, session{ID: rec.ID, Name: rec.Name, Provider: rec.Provider, Model: rec.Model, UpdatedAt: rec.UpdatedAt})
	}
	writeJSON(w, http.StatusOK, out)
}

// events replays durable events and, when follow=1, continues with the live
// stream. Replay is the audit truth; the live part is a view that may drop
// under backpressure.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if sessionID == "" {
		writeError(w, http.StatusBadRequest, "session id is required")
		return
	}
	from, err := parseInt(r.URL.Query().Get("from"), 0)
	if err != nil {
		writeError(w, http.StatusBadRequest, "from must be an integer cursor")
		return
	}
	follow := r.URL.Query().Get("follow") == "1"

	var replay []protocol.Event
	if s.cfg.EventLog != nil {
		replay, err = s.cfg.EventLog.Read(r.Context(), sessionID, from, 0)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if !follow {
		writeJSON(w, http.StatusOK, replay)
		return
	}
	if s.cfg.Subscribe == nil {
		writeError(w, http.StatusNotImplemented, "live streaming is not configured")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	last := from
	for _, ev := range replay {
		if ev.Seq != nil {
			last = *ev.Seq
		}
		if writeErr := writeSSE(w, ev); writeErr != nil {
			return
		}
	}
	flusher.Flush()

	live, release, err := s.cfg.Subscribe(sessionID)
	if err != nil {
		return
	}
	defer release()

	heartbeat := time.NewTicker(s.cfg.Heartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev, ok := <-live:
			if !ok {
				return
			}
			// A durable event already replayed must not be sent twice.
			if ev.Seq != nil && *ev.Seq <= last {
				continue
			}
			if err := writeSSE(w, ev); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) message(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeError(w, http.StatusBadRequest, "text is required")
		return
	}
	err := s.cfg.Sink.Accept(r.Context(), sessionID, protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: body.Text}},
	}}})
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
}

func (s *Server) approval(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Approver == nil {
		writeError(w, http.StatusNotImplemented, "approvals are not configured")
		return
	}
	sessionID, approvalID := r.PathValue("id"), r.PathValue("approvalID")
	var body struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	decision := protocol.ApprovalDecision(body.Decision)
	switch decision {
	case protocol.DecisionAllow, protocol.DecisionAllowOnce, protocol.DecisionAllowSession, protocol.DecisionDeny, protocol.DecisionCancel:
	default:
		writeError(w, http.StatusBadRequest, "unknown decision")
		return
	}
	if err := s.cfg.Approver.Resolve(r.Context(), sessionID, approvalID, decision, body.Reason); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) console(w http.ResponseWriter, r *http.Request) {
	phase, sessions := "unknown", ""
	if s.cfg.Status != nil {
		act, err := s.cfg.Status(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		phase = act.Phase
		for _, sess := range act.Sessions {
			sessions += "<li>" + htmlEscape(sess.ID) + ": " + htmlEscape(sess.Phase) + "</li>"
		}
	}
	agents := "none"
	if len(s.cfg.Agents) > 0 {
		agents = htmlEscape(strings.Join(s.cfg.Agents, ", "))
	}
	if sessions == "" {
		sessions = "<li>no sessions</li>"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, `<!doctype html>
<meta charset="utf-8">
<title>lipstick</title>
<h1>lipstick</h1>
<p>phase: %s</p>
<p>agents: %s</p>
<ul>%s</ul>
`, htmlEscape(phase), agents, sessions)
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Status == nil {
		writeError(w, http.StatusNotFound, "status is not configured")
		return
	}
	act, err := s.cfg.Status(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, act)
}

func (s *Server) agents(w http.ResponseWriter, _ *http.Request) {
	names := s.cfg.Agents
	if names == nil {
		names = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": names})
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

func (s *Server) getMemory(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Memory == nil {
		writeError(w, http.StatusNotFound, "memory is not configured")
		return
	}
	text, err := s.cfg.Memory.Read(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"text": text})
}

func (s *Server) putMemory(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Memory == nil {
		writeError(w, http.StatusNotFound, "memory is not configured")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	text := string(body)
	if strings.Contains(r.Header.Get("Content-Type"), "json") {
		var doc struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		text = doc.Text
	}
	if strings.TrimSpace(text) == "" {
		writeError(w, http.StatusBadRequest, "text is required")
		return
	}
	if err := s.cfg.Memory.Correct(r.Context(), text); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) forgetMemory(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Memory == nil {
		writeError(w, http.StatusNotFound, "memory is not configured")
		return
	}
	var body struct {
		Contains string `json:"contains"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(body.Contains) == "" {
		writeError(w, http.StatusBadRequest, "contains is required")
		return
	}
	n, err := s.cfg.Memory.Forget(r.Context(), body.Contains)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"forgotten": n})
}

func writeSSE(w io.Writer, ev protocol.Event) error {
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if _, writeErr := fmt.Fprintf(w, "event: %s\n", ev.Type); writeErr != nil {
		return writeErr
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", data)
	return err
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func parseInt(s string, def int64) (int64, error) {
	if strings.TrimSpace(s) == "" {
		return def, nil
	}
	var n int64
	_, err := fmt.Sscan(s, &n)
	if err != nil {
		return 0, err
	}
	return n, nil
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return host == "localhost" || isLoopbackHost(host)
}

func isLoopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
