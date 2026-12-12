package ssh

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/environment"
)

func (s *session) registerTools(_ context.Context, reg *capability.Registry) ([]string, error) {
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
			name:   name("ssh_exec"),
			desc:   "Run a shell command in the remote SSH workspace.",
			schema: `{"type":"object","properties":{"command":{"type":"string"},"args":{"type":"array","items":{"type":"string"}},"dir":{"type":"string"}},"required":["command"]}`,
			fn:     s.toolExec,
		},
		{
			name:   name("ssh_read"),
			desc:   "Read a text file from the remote SSH workspace.",
			schema: `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`,
			fn:     s.toolRead,
		},
		{
			name:   name("ssh_write"),
			desc:   "Write a text file in the remote SSH workspace.",
			schema: `{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"]}`,
			fn:     s.toolWrite,
		},
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		err := reg.Register(capability.Tool{
			Name:        t.name,
			Description: t.desc,
			InputSchema: json.RawMessage(t.schema),
			Source:      capability.SourceSandbox,
		}, t.fn)
		if err != nil {
			return names, err
		}
		names = append(names, t.name)
	}
	return names, nil
}

func environmentCommand(path string, args []string, dir string) environment.CommandSpec {
	return environment.CommandSpec{Path: path, Args: args, Dir: dir}
}

func (s *session) toolExec(ctx context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
		Dir     string   `json:"dir"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	res, err := s.RunCommand(ctx, environmentCommand(in.Command, in.Args, in.Dir))
	if err != nil {
		return capability.Errorf("ssh exec: %v", err), nil
	}
	return capability.Text(fmt.Sprintf("exit=%d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)), nil
}

func (s *session) toolRead(ctx context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	data, err := s.ReadFile(ctx, in.Path)
	if err != nil {
		return capability.Errorf("read %s: %v", in.Path, err), nil
	}
	return capability.Text(string(data)), nil
}

func (s *session) toolWrite(ctx context.Context, raw json.RawMessage) (*capability.Result, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return capability.Errorf("invalid arguments: %v", err), nil
	}
	if err := s.WriteFile(ctx, in.Path, []byte(in.Content), 0o644); err != nil {
		return capability.Errorf("write %s: %v", in.Path, err), nil
	}
	return capability.Text("wrote " + in.Path), nil
}
