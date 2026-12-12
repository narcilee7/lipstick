package filesystem

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/environment"
)

const maxReadBytes = 256 * 1024

func (s *session) RegisterTools(_ context.Context, reg *capability.Registry) ([]string, error) {
	tools := []struct {
		tool capability.Tool
		fn   capability.Handler
	}{
		{
			tool: capability.Tool{
				Name:        "fs_read",
				Description: "Read a UTF-8 text file inside the workspace.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"Workspace-relative path"}},"required":["path"]}`),
				Source:      capability.SourceSandbox,
			},
			fn: s.toolRead,
		},
		{
			tool: capability.Tool{
				Name:        "fs_list",
				Description: "List directory entries inside the workspace.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"Directory path, defaults to workspace root"}}}`),
				Source:      capability.SourceSandbox,
			},
			fn: s.toolList,
		},
		{
			tool: capability.Tool{
				Name:        "fs_search",
				Description: "Find files by substring match on their workspace-relative path.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"max_results":{"type":"integer"}},"required":["query"]}`),
				Source:      capability.SourceSandbox,
			},
			fn: s.toolSearch,
		},
	}
	if !s.env.opts.ReadOnly {
		tools = append(tools, struct {
			tool capability.Tool
			fn   capability.Handler
		}{
			tool: capability.Tool{
				Name:        "fs_write",
				Description: "Write a UTF-8 text file inside the workspace, creating parent directories.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"]}`),
				Source:      capability.SourceSandbox,
			},
			fn: s.toolWrite,
		})
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		t.tool.Name = s.env.toolName(t.tool.Name)
		if err := reg.Register(t.tool, t.fn); err != nil {
			return names, err
		}
		names = append(names, t.tool.Name)
	}
	return names, nil
}

func (s *session) toolRead(_ context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	data, err := s.ReadFile(context.Background(), in.Path)
	if err != nil {
		return capability.Errorf("read %s: %v", in.Path, err), nil
	}
	if len(data) > maxReadBytes {
		return capability.Text(fmt.Sprintf("%s\n...[truncated at %d bytes]", data[:maxReadBytes], maxReadBytes)), nil
	}
	return capability.Text(string(data)), nil
}

func (s *session) toolWrite(_ context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	if err := s.WriteFile(context.Background(), in.Path, []byte(in.Content), 0o644); err != nil {
		return capability.Errorf("write %s: %v", in.Path, err), nil
	}
	return capability.Text("wrote " + in.Path), nil
}

func (s *session) toolList(_ context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	entries, err := s.ReadDir(context.Background(), in.Path)
	if err != nil {
		return capability.Errorf("list %s: %v", in.Path, err), nil
	}
	var b strings.Builder
	for _, e := range entries {
		kind := "file"
		if e.IsDir() {
			kind = "dir"
		}
		fmt.Fprintf(&b, "%s\t%s\n", kind, e.Name())
	}
	return capability.Text(b.String()), nil
}

func (s *session) toolSearch(_ context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	if in.MaxResults <= 0 {
		in.MaxResults = 100
	}
	root, err := s.checkOpen()
	if err != nil {
		return nil, err
	}
	var matches []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// Unreadable entries do not abort the search.
			return nil //nolint:nilerr
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.Contains(d.Name(), in.Query) {
			rel, _ := filepath.Rel(root, p)
			matches = append(matches, rel)
			if len(matches) >= in.MaxResults {
				return fs.SkipAll
			}
		}
		return nil
	})
	if err != nil {
		return capability.Errorf("search: %v", err), nil
	}
	return capability.Text(strings.Join(matches, "\n")), nil
}

var _ environment.ToolRegistrar = (*session)(nil)
