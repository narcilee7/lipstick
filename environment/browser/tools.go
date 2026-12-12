package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/chromedp/chromedp"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/environment"
)

func (s *session) RegisterTools(_ context.Context, reg *capability.Registry) ([]string, error) {
	name := func(base string) string {
		if s.env.opts.ToolPrefix == "" {
			return base
		}
		return s.env.opts.ToolPrefix + "__" + base
	}
	tools := []struct {
		name   string
		desc   string
		schema string
		fn     capability.Handler
	}{
		{
			name:   name("browser_navigate"),
			desc:   "Navigate the browser to a URL and wait for the page to load.",
			schema: `{"type":"object","properties":{"url":{"type":"string"}},"required":["url"]}`,
			fn:     s.toolNavigate,
		},
		{
			name:   name("browser_snapshot"),
			desc:   "Return the visible text and interactive element selectors of the current page.",
			schema: `{"type":"object","properties":{"max_chars":{"type":"integer"}}}`,
			fn:     s.toolSnapshot,
		},
		{
			name:   name("browser_click"),
			desc:   "Click a CSS selector on the current page.",
			schema: `{"type":"object","properties":{"selector":{"type":"string"}},"required":["selector"]}`,
			fn:     s.toolClick,
		},
		{
			name:   name("browser_type"),
			desc:   "Type text into a CSS selector (input, textarea or contenteditable).",
			schema: `{"type":"object","properties":{"selector":{"type":"string"},"text":{"type":"string"}},"required":["selector","text"]}`,
			fn:     s.toolType,
		},
		{
			name:   name("browser_eval"),
			desc:   "Evaluate a JavaScript expression in the current page and return its JSON value.",
			schema: `{"type":"object","properties":{"expression":{"type":"string"}},"required":["expression"]}`,
			fn:     s.toolEval,
		},
		{
			name:   name("browser_screenshot"),
			desc:   "Capture a PNG screenshot of the viewport and save it in the session directory.",
			schema: `{"type":"object","properties":{"filename":{"type":"string"}}}`,
			fn:     s.toolScreenshot,
		},
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		if err := reg.Register(capability.Tool{
			Name:        t.name,
			Description: t.desc,
			InputSchema: json.RawMessage(t.schema),
			Source:      capability.SourceSandbox,
		}, t.fn); err != nil {
			return names, err
		}
		names = append(names, t.name)
	}
	return names, nil
}

func (s *session) toolNavigate(ctx context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	bctx, err := s.checkOpen(ctx)
	if err != nil {
		return capability.Errorf("browser unavailable: %v", err), nil
	}
	if runErr := chromedp.Do(bctx,
		chromedp.Navigate(in.URL),
		chromedp.WaitReady("body"),
	); runErr != nil {
		return capability.Errorf("navigate: %v", runErr), nil
	}
	title, err := chromedp.Run(bctx, chromedp.Title())
	if err != nil {
		return capability.Errorf("title: %v", err), nil
	}
	href, err := chromedp.Run(bctx, chromedp.Location())
	if err != nil {
		return capability.Errorf("location: %v", err), nil
	}
	return capability.Text(fmt.Sprintf("title: %s\nurl: %s", title, href)), nil
}

func (s *session) toolSnapshot(ctx context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		MaxChars int `json:"max_chars"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	if in.MaxChars <= 0 {
		in.MaxChars = 8000
	}
	bctx, err := s.checkOpen(ctx)
	if err != nil {
		return capability.Errorf("browser unavailable: %v", err), nil
	}
	text, err := chromedp.Run(bctx, chromedp.Evaluate[string](`document.body ? document.body.innerText : ""`))
	if err != nil {
		return capability.Errorf("snapshot: %v", err), nil
	}
	if len(text) > in.MaxChars {
		text = text[:in.MaxChars] + "\n...[truncated]"
	}
	return capability.Text(text), nil
}

func (s *session) toolClick(ctx context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		Selector string `json:"selector"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	bctx, err := s.checkOpen(ctx)
	if err != nil {
		return capability.Errorf("browser unavailable: %v", err), nil
	}
	if err := chromedp.Do(bctx,
		chromedp.WaitVisible(in.Selector),
		chromedp.Click(in.Selector, chromedp.NodeVisible),
	); err != nil {
		return capability.Errorf("click %s: %v", in.Selector, err), nil
	}
	return capability.Text("clicked " + in.Selector), nil
}

func (s *session) toolType(ctx context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		Selector string `json:"selector"`
		Text     string `json:"text"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	bctx, err := s.checkOpen(ctx)
	if err != nil {
		return capability.Errorf("browser unavailable: %v", err), nil
	}
	if err := chromedp.Do(bctx,
		chromedp.WaitVisible(in.Selector),
		chromedp.SendKeys(in.Selector, in.Text, chromedp.NodeVisible),
	); err != nil {
		return capability.Errorf("type into %s: %v", in.Selector, err), nil
	}
	return capability.Text("typed into " + in.Selector), nil
}

func (s *session) toolEval(ctx context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		Expression string `json:"expression"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	bctx, err := s.checkOpen(ctx)
	if err != nil {
		return capability.Errorf("browser unavailable: %v", err), nil
	}
	value, err := chromedp.Run(bctx, chromedp.Evaluate[any](in.Expression))
	if err != nil {
		return capability.Errorf("eval: %v", err), nil
	}
	out, err := json.Marshal(value)
	if err != nil {
		return capability.Errorf("eval result: %v", err), nil
	}
	return capability.Text(string(out)), nil
}

func (s *session) toolScreenshot(ctx context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	bctx, err := s.checkOpen(ctx)
	if err != nil {
		return capability.Errorf("browser unavailable: %v", err), nil
	}
	png, err := chromedp.Run(bctx, chromedp.FullScreenshot(90))
	if err != nil {
		return capability.Errorf("screenshot: %v", err), nil
	}
	name := in.Filename
	if name == "" {
		name = "screenshot.png"
	}
	path, err := environment.ResolvePath(s.workDir, name)
	if err != nil {
		return capability.Errorf("screenshot path: %v", err), nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return capability.Errorf("screenshot mkdir: %v", err), nil
	}
	if err := os.WriteFile(path, png, 0o600); err != nil {
		return capability.Errorf("save screenshot: %v", err), nil
	}
	return &capability.Result{Content: []capability.Content{
		{Type: "image", MIMEType: "image/png", Data: png},
		{Type: "text", Text: "saved " + path},
	}}, nil
}
