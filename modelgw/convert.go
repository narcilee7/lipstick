package modelgw

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/maximhq/bifrost/core/schemas"
)

// The OpenAI wire shapes the gateway accepts. Only the fields that are actually
// translated are declared: an unknown field is rejected rather than dropped,
// because a silently ignored `tools` array produces a model that "ignored" the
// tool and no error to debug.
type chatRequest struct {
	Model               string          `json:"model"`
	Messages            []chatMessage   `json:"messages"`
	Stream              bool            `json:"stream,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	TopP                *float64        `json:"top_p,omitempty"`
	MaxTokens           *int            `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int            `json:"max_completion_tokens,omitempty"`
	Stop                json.RawMessage `json:"stop,omitempty"`
	User                *string         `json:"user,omitempty"`
	N                   *int            `json:"n,omitempty"`
	Tools               json.RawMessage `json:"tools,omitempty"`
	ToolChoice          json.RawMessage `json:"tool_choice,omitempty"`
	ResponseFormat      json.RawMessage `json:"response_format,omitempty"`
}

type chatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Name    string          `json:"name,omitempty"`
}

// ErrUnsupported marks request features this surface does not translate yet.
// Returning it loudly is the point: a gateway that drops tools or images
// silently looks like a model-quality problem.
var ErrUnsupported = errors.New("modelgw: unsupported request feature")

// toBifrostRequest translates an OpenAI chat request into the library's request.
func toBifrostRequest(req *chatRequest, defaultProvider string) (*schemas.BifrostChatRequest, error) {
	if req.Model == "" {
		return nil, errors.New("modelgw: model is required")
	}
	if len(req.Messages) == 0 {
		return nil, errors.New("modelgw: messages is required")
	}
	if len(req.Tools) > 0 || len(req.ToolChoice) > 0 {
		return nil, fmt.Errorf("%w: tools/tool_choice", ErrUnsupported)
	}
	if len(req.ResponseFormat) > 0 {
		return nil, fmt.Errorf("%w: response_format", ErrUnsupported)
	}
	if req.N != nil && *req.N > 1 {
		return nil, fmt.Errorf("%w: n>1", ErrUnsupported)
	}

	provider, model := schemas.ParseModelString(req.Model, schemas.ModelProvider(defaultProvider))

	input := make([]schemas.ChatMessage, 0, len(req.Messages))
	for i, m := range req.Messages {
		content, err := contentString(m.Content)
		if err != nil {
			return nil, fmt.Errorf("modelgw: messages[%d]: %w", i, err)
		}
		msg := schemas.ChatMessage{
			Role:    schemas.ChatMessageRole(m.Role),
			Content: &schemas.ChatMessageContent{ContentStr: &content},
		}
		if m.Name != "" {
			name := m.Name
			msg.Name = &name
		}
		input = append(input, msg)
	}

	params := &schemas.ChatParameters{
		Temperature: req.Temperature,
		TopP:        req.TopP,
		User:        req.User,
	}
	if req.MaxCompletionTokens != nil {
		params.MaxCompletionTokens = req.MaxCompletionTokens
	} else {
		params.MaxCompletionTokens = req.MaxTokens
	}
	if len(req.Stop) > 0 {
		stop, err := stopStrings(req.Stop)
		if err != nil {
			return nil, err
		}
		params.Stop = stop
	}

	return &schemas.BifrostChatRequest{
		Provider: provider,
		Model:    model,
		Input:    input,
		Params:   params,
	}, nil
}

// contentString accepts the two OpenAI content forms this surface supports:
// a plain string, and an array whose parts are all text.
func contentString(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", fmt.Errorf("%w: content shape", ErrUnsupported)
	}
	var out string
	for _, p := range parts {
		if p.Type != "text" {
			return "", fmt.Errorf("%w: content part %q (images are not translated yet)", ErrUnsupported, p.Type)
		}
		out += p.Text
	}
	return out, nil
}

func stopStrings(raw json.RawMessage) ([]string, error) {
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return []string{one}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err == nil {
		return many, nil
	}
	return nil, fmt.Errorf("%w: stop", ErrUnsupported)
}

// --- responses ---

type chatResponse struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []choice `json:"choices"`
	Usage   *usage   `json:"usage,omitempty"`
}

type choice struct {
	Index        int     `json:"index"`
	Message      message `json:"message"`
	FinishReason *string `json:"finish_reason"`
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type streamChunk struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []deltaChoice `json:"choices"`
	Usage   *usage        `json:"usage,omitempty"`
}

type deltaChoice struct {
	Index        int     `json:"index"`
	Delta        delta   `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

type delta struct {
	Role    string `json:"role,omitempty"`
	Content string `json:"content,omitempty"`
}

// fromBifrostResponse translates a library response into the OpenAI shape.
func fromBifrostResponse(res *schemas.BifrostChatResponse) *chatResponse {
	out := &chatResponse{
		ID:      res.ID,
		Object:  "chat.completion",
		Created: int64(res.Created),
		Model:   res.Model,
	}
	for _, c := range res.Choices {
		if c.ChatNonStreamResponseChoice == nil || c.ChatNonStreamResponseChoice.Message == nil {
			continue
		}
		msg := c.ChatNonStreamResponseChoice.Message
		content := ""
		if msg.Content != nil && msg.Content.ContentStr != nil {
			content = *msg.Content.ContentStr
		}
		out.Choices = append(out.Choices, choice{
			Index:        c.Index,
			Message:      message{Role: string(msg.Role), Content: content},
			FinishReason: c.FinishReason,
		})
	}
	if res.Usage != nil {
		out.Usage = &usage{
			PromptTokens:     res.Usage.PromptTokens,
			CompletionTokens: res.Usage.CompletionTokens,
			TotalTokens:      res.Usage.TotalTokens,
		}
	}
	return out
}

// fromBifrostChunk translates one streamed chunk. A chunk carrying no content
// and no finish reason is skipped (role-only and keep-alive frames add nothing
// a client can render, and some clients mis-count empty deltas as tokens).
func fromBifrostChunk(ch *schemas.BifrostChatResponse) (*streamChunk, bool) {
	out := &streamChunk{
		ID:      ch.ID,
		Object:  "chat.completion.chunk",
		Created: int64(ch.Created),
		Model:   ch.Model,
	}
	useful := false
	for _, c := range ch.Choices {
		if c.ChatStreamResponseChoice == nil || c.ChatStreamResponseChoice.Delta == nil {
			continue
		}
		d := c.ChatStreamResponseChoice.Delta
		dc := deltaChoice{Index: c.Index, FinishReason: c.FinishReason}
		if d.Role != nil {
			dc.Delta.Role = *d.Role
			useful = true
		}
		if d.Content != nil && *d.Content != "" {
			dc.Delta.Content = *d.Content
			useful = true
		}
		if c.FinishReason != nil {
			useful = true
		}
		out.Choices = append(out.Choices, dc)
	}
	if ch.Usage != nil {
		out.Usage = &usage{
			PromptTokens:     ch.Usage.PromptTokens,
			CompletionTokens: ch.Usage.CompletionTokens,
			TotalTokens:      ch.Usage.TotalTokens,
		}
	}
	return out, useful
}

// errorBody renders an OpenAI-shaped error, which is what clients parse.
type errorBody struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code,omitempty"`
	} `json:"error"`
}

func errorJSON(errType, msg string, code any) errorBody {
	var b errorBody
	b.Error.Message = msg
	b.Error.Type = errType
	b.Error.Code = code
	return b
}
