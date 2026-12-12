package modelgw_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lipstick-dev/lipstick/modelgw"
)

// upstream is a stub OpenAI server. The gateway's provider layer talks to it
// over real HTTP, so the test covers the whole path without network access.
type upstream struct {
	mu       sync.Mutex
	requests []string
	stream   bool
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	u.requests = append(u.requests, r.URL.Path)
	stream := u.stream
	u.mu.Unlock()

	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.NotFound(w, r)
		return
	}
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, part := range []string{"he", "llo"} {
			chunk := fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"delta":{"content":%q},"finish_reason":null}]}`, part)
			fmt.Fprintf(w, "data: %s\n\n", chunk)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		fmt.Fprint(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{
		"id":"chatcmpl-1","object":"chat.completion","created":1700000000,"model":"gpt-4o-mini",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hello from upstream"},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}
	}`)
}

func newGateway(t *testing.T, up *upstream, authToken string) *httptest.Server {
	t.Helper()
	upSrv := httptest.NewServer(up)
	t.Cleanup(upSrv.Close)

	cfg := &modelgw.Config{
		Listen:          "127.0.0.1:0",
		DefaultProvider: "openai",
		AuthToken:       authToken,
		Providers: []modelgw.ProviderConfig{{
			Name:    "openai",
			BaseURL: upSrv.URL,
			Models:  []string{"gpt-4o-mini"},
			Keys:    []modelgw.KeyConfig{{Name: "k1", Value: "sk-test"}},
		}},
	}
	srv, err := modelgw.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	gw := httptest.NewServer(srv.Handler())
	t.Cleanup(gw.Close)
	return gw
}

func post(t *testing.T, url, token, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

const chatBody = `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`

func TestChatCompletionRoundTrip(t *testing.T) {
	up := &upstream{}
	gw := newGateway(t, up, "")

	resp := post(t, gw.URL, "", chatBody)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, body)
	}
	var got struct {
		Object  string `json:"object"`
		Choices []struct {
			Message struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Object != "chat.completion" {
		t.Fatalf("object = %q", got.Object)
	}
	if len(got.Choices) != 1 || got.Choices[0].Message.Content != "hello from upstream" {
		t.Fatalf("choices = %+v", got.Choices)
	}
	if got.Choices[0].Message.Role != "assistant" || got.Choices[0].FinishReason != "stop" {
		t.Fatalf("choice = %+v", got.Choices[0])
	}
	if got.Usage.TotalTokens != 7 {
		t.Fatalf("usage = %+v", got.Usage)
	}
	if len(up.requests) != 1 || !strings.HasSuffix(up.requests[0], "/chat/completions") {
		t.Fatalf("upstream saw %v", up.requests)
	}
}

func TestProviderPrefixedModel(t *testing.T) {
	up := &upstream{}
	gw := newGateway(t, up, "")
	resp := post(t, gw.URL, "", `{"model":"openai/gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, body)
	}
}

func TestStreamingRelaysChunks(t *testing.T) {
	up := &upstream{stream: true}
	gw := newGateway(t, up, "")

	resp := post(t, gw.URL, "", `{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type = %q", ct)
	}

	var text strings.Builder
	sawDone := false
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "[DONE]" {
			sawDone = true
			break
		}
		var chunk struct {
			Object  string `json:"object"`
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			t.Fatalf("chunk %q: %v", payload, err)
		}
		if chunk.Object != "chat.completion.chunk" {
			t.Fatalf("object = %q", chunk.Object)
		}
		for _, c := range chunk.Choices {
			text.WriteString(c.Delta.Content)
		}
	}
	if !sawDone {
		t.Fatal("stream never terminated with [DONE]")
	}
	if text.String() != "hello" {
		t.Fatalf("streamed text = %q, want hello", text.String())
	}
}

func TestAuthAcceptsCaseInsensitiveBearerPrefix(t *testing.T) {
	up := &upstream{}
	gw := newGateway(t, up, "sekret")
	req, err := http.NewRequest(http.MethodPost, gw.URL+"/v1/chat/completions", strings.NewReader(chatBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "bearer sekret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("lowercase bearer = %d, want 200", resp.StatusCode)
	}
}

func TestAuthIsRequiredWhenConfigured(t *testing.T) {
	up := &upstream{}
	gw := newGateway(t, up, "sekret")

	resp := post(t, gw.URL, "", chatBody)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token = %d, want 401", resp.StatusCode)
	}

	resp = post(t, gw.URL, "sekret", chatBody)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("with token = %d, want 200", resp.StatusCode)
	}
}

// Anything this surface cannot translate must fail loudly: a silently dropped
// tools array looks like a model-quality bug, not a gateway bug.
func TestUnsupportedFeaturesAreRejected(t *testing.T) {
	up := &upstream{}
	gw := newGateway(t, up, "")
	cases := map[string]string{
		"tools":           `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function"}]}`,
		"response_format": `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"json_object"}}`,
		"image content":   `{"model":"gpt-4o-mini","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"http://x"}}]}]}`,
	}
	for name, body := range cases {
		resp := post(t, gw.URL, "", body)
		if resp.StatusCode != http.StatusNotImplemented {
			_ = resp.Body.Close()
			t.Fatalf("%s = %d, want 501", name, resp.StatusCode)
		}
		var eb struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&eb); err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if !strings.Contains(eb.Error.Message, "unsupported") {
			t.Fatalf("%s message = %q", name, eb.Error.Message)
		}
	}
	if len(up.requests) != 0 {
		t.Fatalf("unsupported requests reached upstream: %v", up.requests)
	}
}

func TestUnknownFieldIsRejected(t *testing.T) {
	up := &upstream{}
	gw := newGateway(t, up, "")
	resp := post(t, gw.URL, "", `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}],"logit_bias":{}}`)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestHealthAndModels(t *testing.T) {
	up := &upstream{}
	gw := newGateway(t, up, "")

	resp, err := http.Get(gw.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health = %d", resp.StatusCode)
	}

	resp, err = http.Get(gw.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	if len(list.Data) != 1 || list.Data[0].ID != "openai/gpt-4o-mini" {
		t.Fatalf("models = %+v", list.Data)
	}
}

func TestConfigValidation(t *testing.T) {
	base := func() modelgw.Config {
		return modelgw.Config{
			Providers: []modelgw.ProviderConfig{{Name: "openai", Keys: []modelgw.KeyConfig{{Value: "sk-x"}}}},
		}
	}

	t.Run("no providers", func(t *testing.T) {
		cfg := modelgw.Config{}
		if err := cfg.Validate(); err == nil {
			t.Fatal("accepted empty config")
		}
	})

	t.Run("provider without keys", func(t *testing.T) {
		cfg := modelgw.Config{Providers: []modelgw.ProviderConfig{{Name: "openai"}}}
		if err := cfg.Validate(); err == nil {
			t.Fatal("accepted provider with no keys")
		}
	})

	t.Run("open listener without token", func(t *testing.T) {
		cfg := base()
		cfg.Listen = "0.0.0.0:8787"
		if err := cfg.Validate(); err == nil {
			t.Fatal("accepted internet-reachable gateway without auth")
		}
	})

	t.Run("loopback without token is fine", func(t *testing.T) {
		cfg := base()
		cfg.Listen = "127.0.0.1:8787"
		if err := cfg.Validate(); err != nil {
			t.Fatalf("loopback rejected: %v", err)
		}
	})

	t.Run("defaults", func(t *testing.T) {
		cfg := base()
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		if cfg.Listen != "127.0.0.1:8787" || cfg.DefaultProvider != "openai" {
			t.Fatalf("defaults = %q %q", cfg.Listen, cfg.DefaultProvider)
		}
		if cfg.Providers[0].Keys[0].Weight != 1 {
			t.Fatalf("weight default = %v", cfg.Providers[0].Keys[0].Weight)
		}
	})

	t.Run("unknown default provider", func(t *testing.T) {
		cfg := base()
		cfg.DefaultProvider = "nope"
		if err := cfg.Validate(); err == nil {
			t.Fatal("accepted unknown default provider")
		}
	})

	t.Run("duplicate provider", func(t *testing.T) {
		cfg := modelgw.Config{Providers: []modelgw.ProviderConfig{
			{Name: "openai", Keys: []modelgw.KeyConfig{{Value: "a"}}},
			{Name: "openai", Keys: []modelgw.KeyConfig{{Value: "b"}}},
		}}
		if err := cfg.Validate(); err == nil {
			t.Fatal("accepted duplicate provider")
		}
	})
}

func TestLoadConfigRejectsUnknownFields(t *testing.T) {
	_, err := modelgw.LoadConfig(strings.NewReader(`{"listen":"127.0.0.1:1","provider":[{"name":"openai"}]}`))
	if err == nil {
		t.Fatal("typo in a config key was ignored")
	}
}
