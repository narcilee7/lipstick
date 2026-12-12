// Package capability is the host side of the Capability Bridge: the catalog
// of tools lipstick offers to harnesses, and the entry point the MCP ingress
// serves them through.
//
// The catalog is deliberately transport-agnostic. A harness reaches these
// tools over MCP (gateway/mcp), and later surfaces (HTTP, ACP) reuse the same
// registry, so a tool is registered once and reachable from every face.
package capability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// Errors the registry reports.
var (
	// ErrDuplicateTool: two tools with the same name. MCP identifies tools by
	// name alone, so a collision is a registration bug, not a runtime case.
	ErrDuplicateTool = errors.New("capability: duplicate tool name")
	// ErrUnknownTool: the harness called a tool that is not registered.
	ErrUnknownTool = errors.New("capability: unknown tool")
	// ErrNoHandler: a tool was registered without an implementation.
	ErrNoHandler = errors.New("capability: tool has no handler")
)

// Source records where a tool comes from, for audit and for deciding what may
// be revoked when a definition is unloaded.
type Source string

const (
	SourceHost    Source = "host"    // built into lipstick
	SourceMCP     Source = "mcp"     // proxied from an upstream MCP server
	SourceAgent   Source = "agent"   // supplied by an agent definition
	SourceSandbox Source = "sandbox" // provided by the sandbox environment
)

// Tool is one callable capability.
//
// InputSchema must be a JSON Schema object. It is passed through to the
// client verbatim: the schema is the contract the model reads, so rewriting it
// (adding, renaming or narrowing fields) would silently change behavior.
type Tool struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	Source      Source
}

// Content is one piece of tool output.
type Content struct {
	Type     string // "text" | "image"
	Text     string
	MIMEType string
	Data     []byte
}

// Result is what a tool returns. IsError marks a tool-level failure that the
// model should see and react to, as opposed to a protocol error.
type Result struct {
	Content []Content
	IsError bool
}

// Text builds a plain text result.
func Text(s string) *Result { return &Result{Content: []Content{{Type: "text", Text: s}}} }

// Errorf builds an error result the model can read.
func Errorf(format string, args ...any) *Result {
	return &Result{Content: []Content{{Type: "text", Text: fmt.Sprintf(format, args...)}}, IsError: true}
}

// Handler executes a tool call. args is the raw JSON the caller sent; the
// handler owns validation because only it knows the real types.
type Handler func(ctx context.Context, args json.RawMessage) (*Result, error)

type entry struct {
	tool    Tool
	handler Handler
}

// Guard runs before a tool executes. A non-nil error refuses the call; the
// registry does not interpret it. Composition uses this so a connector's
// tools pass through the same approval broker as everything else, while a
// tool with no guard keeps the previous behavior.
type Guard func(ctx context.Context, name string, args json.RawMessage) error

// Registry is the tool catalog. It is safe for concurrent use: tools are
// registered while sessions are live.
type Registry struct {
	mu    sync.RWMutex
	tools map[string]entry
	guard Guard
}

// NewRegistry builds an empty catalog.
func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]entry)}
}

// Register adds a tool. Re-registering the same name with a different handler
// is an error: tool identity is the name, and silently swapping implementations
// under a live session is how a model ends up calling something it was not told
// about.
func (r *Registry) Register(tool Tool, h Handler) error {
	if tool.Name == "" {
		return errors.New("capability: tool name is required")
	}
	if h == nil {
		return fmt.Errorf("%w: %s", ErrNoHandler, tool.Name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tools[tool.Name]; ok {
		return fmt.Errorf("%w: %s", ErrDuplicateTool, tool.Name)
	}
	r.tools[tool.Name] = entry{tool: tool, handler: h}
	return nil
}

// Unregister removes a tool. Removing an absent tool is a no-op so unload
// paths can be idempotent.
func (r *Registry) Unregister(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.tools, name)
}

// UnregisterSource removes every tool from one source, which is how a
// definition's tools are revoked when it unloads.
func (r *Registry) UnregisterSource(src Source) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for name, e := range r.tools {
		if e.tool.Source == src {
			delete(r.tools, name)
			n++
		}
	}
	return n
}

// List returns the catalog ordered by name, which keeps tool listings stable
// across restarts and map iteration order.
func (r *Registry) List() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Tool, 0, len(r.tools))
	for _, e := range r.tools {
		out = append(out, e.tool)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get returns one tool.
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.tools[name]
	return e.tool, ok
}

// SetGuard installs the pre-call check. Nil clears it. A guard set while
// calls are in flight applies to subsequent calls only.
func (r *Registry) SetGuard(g Guard) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.guard = g
	r.mu.Unlock()
}

// Call executes a tool. The registry type-asserts nothing and rewrites nothing:
// arguments go to the handler exactly as they arrived. A guard that refuses
// the call returns before the handler runs.
func (r *Registry) Call(ctx context.Context, name string, args json.RawMessage) (*Result, error) {
	r.mu.RLock()
	e, ok := r.tools[name]
	guard := r.guard
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownTool, name)
	}
	if guard != nil {
		if err := guard(ctx, name, args); err != nil {
			return nil, err
		}
	}
	res, err := e.handler(ctx, args)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return Text(""), nil
	}
	return res, nil
}

// Len reports how many tools are registered.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.tools)
}
