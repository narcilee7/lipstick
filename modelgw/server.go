package modelgw

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
)

// Server is the HTTP face: OpenAI-compatible endpoints backed by the provider
// pool the library manages.
type Server struct {
	cfg      *Config
	bf       *bifrost.Bifrost
	handler  http.Handler
	now      func() time.Time
	shutdown func()
}

// New builds the gateway. The upstream library is initialized with a static
// account built from cfg; provider behavior comes from the library.
func New(ctx context.Context, cfg *Config) (*Server, error) {
	if cfg == nil {
		return nil, errors.New("modelgw: config is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	bf, err := bifrost.Init(ctx, schemas.BifrostConfig{
		Account: newAccount(cfg),
	})
	if err != nil {
		return nil, fmt.Errorf("modelgw: init: %w", err)
	}
	s := &Server{cfg: cfg, bf: bf, now: time.Now}
	s.handler = s.routes()
	s.shutdown = bf.Shutdown
	return s, nil
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler { return s.handler }

// Close releases the provider pools.
func (s *Server) Close() { s.shutdown() }

// routes wires the HTTP surface. Routing, request IDs and panic recovery come
// from chi (see the "framework choices" table in ADR-0003) rather than from
// hand-written plumbing.
//
// Two standard middlewares are deliberately absent:
//   - Timeout: a streamed completion legitimately outlives any fixed budget,
//     and a deadline middleware would cut the answer in half.
//   - Compress: buffering a response to compress it is exactly what an SSE
//     stream must not do.
func (s *Server) routes() http.Handler {
	r := chi.NewRouter()
	r.Use(
		middleware.RequestID,
		middleware.RealIP,
		middleware.Recoverer,
	)
	r.Post("/v1/chat/completions", s.authorized(s.handleChat))
	r.Get("/v1/models", s.authorized(s.handleModels))
	r.Get("/healthz", s.handleHealth)
	return r
}

// authorized gates everything but health: an operator's key pool is money.
func (s *Server) authorized(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.AuthToken == "" {
			next(w, r)
			return
		}
		token := bearerToken(r.Header.Get("Authorization"))
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.AuthToken)) != 1 {
			writeError(w, http.StatusUnauthorized, errorJSON("authentication_error", "invalid api key", "invalid_api_key"))
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":    "ok",
		"providers": s.cfg.providerNames(),
	})
}

func (s *Server) handleModels(w http.ResponseWriter, _ *http.Request) {
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		OwnedBy string `json:"owned_by"`
	}
	out := struct {
		Object string  `json:"object"`
		Data   []model `json:"data"`
	}{Object: "list"}
	for _, p := range s.cfg.Providers {
		for _, m := range p.Models {
			out.Data = append(out.Data, model{ID: p.Name + "/" + m, Object: "model", OwnedBy: p.Name})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// handleChat is the one endpoint a harness actually needs.
func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	var req chatRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, errorJSON("invalid_request_error", err.Error(), "invalid_body"))
		return
	}

	bfReq, err := toBifrostRequest(&req, s.cfg.DefaultProvider)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrUnsupported) {
			status = http.StatusNotImplemented
		}
		writeError(w, status, errorJSON("invalid_request_error", err.Error(), "unsupported"))
		return
	}

	ctx := schemas.NewBifrostContext(r.Context(), time.Time{})

	if req.Stream {
		s.streamChat(ctx, w, bfReq)
		return
	}
	res, bfErr := s.bf.ChatCompletionRequest(ctx, bfReq)
	if bfErr != nil {
		writeBifrostError(w, bfErr)
		return
	}
	writeJSON(w, http.StatusOK, fromBifrostResponse(res))
}

// streamChat relays SSE frames as they arrive. Flushing per frame matters: a
// buffered stream is indistinguishable from a hung model.
func (s *Server) streamChat(ctx *schemas.BifrostContext, w http.ResponseWriter, req *schemas.BifrostChatRequest) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, errorJSON("server_error", "streaming unsupported by transport", nil))
		return
	}
	stream, bfErr := s.bf.ChatCompletionStreamRequest(ctx, req)
	if bfErr != nil {
		writeBifrostError(w, bfErr)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	for item := range stream {
		if item == nil {
			continue
		}
		if item.BifrostError != nil {
			// Mid-stream failures have no HTTP status left to send; the
			// client gets an error frame, which is what the OpenAI SDKs
			// expect.
			writeSSE(w, mustJSON(errorJSON("server_error", item.BifrostError.Error.Message, nil)))
			break
		}
		if item.BifrostChatResponse == nil {
			continue
		}
		chunk, useful := fromBifrostChunk(item.BifrostChatResponse)
		if !useful {
			continue
		}
		writeSSE(w, mustJSON(chunk))
		flusher.Flush()
	}
	writeSSE(w, "[DONE]")
	flusher.Flush()
}

// writeSSE emits one pre-encoded event, followed by the blank line SSE
// requires.
func writeSSE(w http.ResponseWriter, data string) {
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return `{"error":{"message":"marshal failure","type":"server_error"}}`
	}
	return string(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, body errorBody) {
	writeJSON(w, status, body)
}

// writeBifrostError maps a library error onto an HTTP response, preserving the
// upstream status code when the library reports one.
func writeBifrostError(w http.ResponseWriter, err *schemas.BifrostError) {
	status := http.StatusBadGateway
	if err.StatusCode != nil && *err.StatusCode >= 400 && *err.StatusCode <= 599 {
		status = *err.StatusCode
	}
	msg := "upstream request failed"
	if err.Error != nil && err.Error.Message != "" {
		msg = err.Error.Message
	}
	var code any
	if err.Error != nil && err.Error.Code != nil {
		code = *err.Error.Code
	}
	writeError(w, status, errorJSON("upstream_error", msg, code))
}

func bearerToken(header string) string {
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(header[len(prefix):])
}
