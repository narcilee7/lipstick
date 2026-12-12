package browser_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/browser"
)

func TestBrowserTools(t *testing.T) {
	if _, err := browser.DetectChrome(); err != nil {
		t.Skipf("Chrome not installed: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html>
<html><head><title>lipstick test</title></head>
<body>
  <h1>Welcome</h1>
  <input id="name" />
  <button id="go" onclick="document.getElementById('out').textContent = 'Hi ' + document.getElementById('name').value">Go</button>
  <div id="out"></div>
</body></html>`))
	}))
	defer srv.Close()

	ctx := t.Context()
	env := browser.New(browser.Options{Name: "test-browser"})
	defer func() { _ = env.Close(ctx) }()
	sess, err := env.Open(ctx, environment.SessionSpec{})
	if err != nil {
		t.Fatalf("open browser: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	reg := capability.NewRegistry()
	binding, err := environment.BindTools(ctx, sess, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = binding.Close() }()

	res, err := reg.Call(ctx, "browser_navigate", json.RawMessage(`{"url":"`+srv.URL+`"}`))
	if err != nil || res.IsError || !strings.Contains(res.Content[0].Text, "lipstick test") {
		t.Fatalf("navigate: %+v err=%v", res, err)
	}
	res, err = reg.Call(ctx, "browser_type", json.RawMessage(`{"selector":"#name","text":"Lipstick"}`))
	if err != nil || res.IsError {
		t.Fatalf("type: %+v err=%v", res, err)
	}
	res, err = reg.Call(ctx, "browser_click", json.RawMessage(`{"selector":"#go"}`))
	if err != nil || res.IsError {
		t.Fatalf("click: %+v err=%v", res, err)
	}
	res, err = reg.Call(ctx, "browser_eval", json.RawMessage(`{"expression":"document.getElementById('out').textContent"}`))
	if err != nil || res.IsError || !strings.Contains(res.Content[0].Text, "Hi Lipstick") {
		t.Fatalf("eval: %+v err=%v", res, err)
	}
	res, err = reg.Call(ctx, "browser_snapshot", json.RawMessage(`{}`))
	if err != nil || res.IsError || !strings.Contains(res.Content[0].Text, "Welcome") {
		t.Fatalf("snapshot: %+v err=%v", res, err)
	}
	res, err = reg.Call(ctx, "browser_screenshot", json.RawMessage(`{"filename":"shot.png"}`))
	if err != nil || res.IsError {
		t.Fatalf("screenshot: %+v err=%v", res, err)
	}
}

// Opening a browser session must not launch Chrome: the tool set is registered
// before any page exists, and a missing browser becomes a tool error, not a
// dead session.
func TestOpenDefersChromeStart(t *testing.T) {
	ctx := context.Background()
	env := browser.New(browser.Options{ExecPath: "/nonexistent/lipstick-chrome"})
	sess, err := env.Open(ctx, environment.SessionSpec{ID: "lazy"})
	if err != nil {
		t.Fatalf("Open started the browser: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	reg := capability.NewRegistry()
	if _, err := environment.BindTools(ctx, sess, reg); err != nil {
		t.Fatalf("binding tools required a browser: %v", err)
	}
	res, err := reg.Call(ctx, "browser_navigate", json.RawMessage(`{"url":"https://example.com"}`))
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].Text, "browser unavailable") {
		t.Fatalf("result = %+v", res)
	}
}
