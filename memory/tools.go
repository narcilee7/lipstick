package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/lipstick-dev/lipstick/capability"
)

// Canonical memory tool names. They are deliberately plain and stable: an
// agent definition may refer to them, and renaming one is a migration.
const (
	ToolSearch = "memory_search"
	ToolGet    = "memory_get"
	ToolWrite  = "memory_write"
)

// MaxToolReadBytes bounds what memory_get returns to a model. The durable file
// limit is larger because curation and auditing may need the whole document;
// prompt material should stay small.
const MaxToolReadBytes = 64 * 1024

const searchSchema = `{
  "type": "object",
  "properties": {
    "query": {"type": "string", "description": "Lexical query; all terms are matched against memory lines."},
    "limit": {"type": "integer", "minimum": 1, "maximum": 50, "description": "Maximum hits to return (default 10)."}
  },
  "required": ["query"],
  "additionalProperties": false
}`

const getSchema = `{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Logical path: MEMORY.md or memory/YYYY-MM-DD.md."}
  },
  "required": ["path"],
  "additionalProperties": false
}`

const writeSchema = `{
  "type": "object",
  "properties": {
    "content": {"type": "string", "description": "Markdown content to persist."},
    "mode": {
      "type": "string",
      "enum": ["append", "curate"],
      "description": "append writes to today's daily log; curate replaces MEMORY.md."
    }
  },
  "required": ["content"],
  "additionalProperties": false
}`

// RegisterTools adds the memory tools to an existing capability registry. That
// registry is already served over MCP (gateway/mcp) and later over other faces,
// so this function does not invent a second tool transport.
//
// Writes from this surface are trusted-agent writes and still pass through the
// Store's Authorizer. External content must enter through AppendDaily with
// SourceExternal, which routes it to quarantine instead of this tool.
func RegisterTools(reg *capability.Registry, store *Store) error {
	if reg == nil {
		return errors.New("memory: capability registry is required")
	}
	if store == nil {
		return errors.New("memory: store is required")
	}
	tools := []struct {
		tool    capability.Tool
		handler capability.Handler
	}{
		{
			tool: capability.Tool{
				Name:        ToolSearch,
				Description: "Search curated memory and daily logs. Returns matching lines with logical path and line number.",
				InputSchema: json.RawMessage(searchSchema),
				Source:      capability.SourceHost,
			},
			handler: func(ctx context.Context, args json.RawMessage) (*capability.Result, error) {
				return handleSearch(ctx, store, args)
			},
		},
		{
			tool: capability.Tool{
				Name:        ToolGet,
				Description: "Read one memory file: MEMORY.md or memory/YYYY-MM-DD.md.",
				InputSchema: json.RawMessage(getSchema),
				Source:      capability.SourceHost,
			},
			handler: func(ctx context.Context, args json.RawMessage) (*capability.Result, error) {
				return handleGet(ctx, store, args)
			},
		},
		{
			tool: capability.Tool{
				Name:        ToolWrite,
				Description: "Persist memory. Writes pass through the configured memory policy, which may deny them.",
				InputSchema: json.RawMessage(writeSchema),
				Source:      capability.SourceHost,
			},
			handler: func(ctx context.Context, args json.RawMessage) (*capability.Result, error) {
				return handleWrite(ctx, store, args)
			},
		},
	}
	for _, t := range tools {
		if err := reg.Register(t.tool, t.handler); err != nil {
			return err
		}
	}
	return nil
}

func handleSearch(ctx context.Context, store *Store, raw json.RawMessage) (*capability.Result, error) {
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return capability.Errorf("memory_search: %v", err), nil
	}
	hits, err := store.Search(ctx, args.Query, SearchOptions{Limit: args.Limit})
	if err != nil {
		return capability.Errorf("memory_search: %v", err), nil
	}
	if len(hits) == 0 {
		return capability.Text("no matches"), nil
	}
	lines := make([]string, len(hits))
	for i, h := range hits {
		lines[i] = formatHit(h)
	}
	return capability.Text(strings.Join(lines, "\n")), nil
}

func handleGet(ctx context.Context, store *Store, raw json.RawMessage) (*capability.Result, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return capability.Errorf("memory_get: %v", err), nil
	}
	if IsQuarantine(args.Path) {
		return capability.Errorf("memory_get: quarantine is not readable through the model-facing tool"), nil
	}
	data, err := store.ReadFile(ctx, args.Path)
	if err != nil {
		return capability.Errorf("memory_get: %v", err), nil
	}
	text := string(stripViewMeta(data))
	if len(text) > MaxToolReadBytes {
		text = truncateAtBoundary(text, MaxToolReadBytes) + "\n… [truncated]\n"
	}
	return capability.Text(text), nil
}

func handleWrite(ctx context.Context, store *Store, raw json.RawMessage) (*capability.Result, error) {
	var args struct {
		Content string `json:"content"`
		Mode    string `json:"mode"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return capability.Errorf("memory_write: %v", err), nil
	}
	if strings.TrimSpace(args.Content) == "" {
		return capability.Errorf("memory_write: content is required"), nil
	}
	prov := Provenance{Source: SourceAgent, Ref: "memory_write", Trust: Trusted}
	switch args.Mode {
	case "", "append":
		rel, err := store.AppendDaily(ctx, Entry{Text: args.Content, Provenance: prov})
		if err != nil {
			return capability.Errorf("memory_write: %v", err), nil
		}
		return capability.Text("appended " + rel), nil
	case "curate":
		if err := store.Curate(ctx, []byte(args.Content), prov); err != nil {
			return capability.Errorf("memory_write: %v", err), nil
		}
		return capability.Text("curated " + CuratedFile), nil
	default:
		return capability.Errorf("memory_write: unknown mode %q", args.Mode), nil
	}
}

func decodeArgs(raw json.RawMessage, dst any) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}
