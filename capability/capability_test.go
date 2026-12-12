package capability_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/capability"
)

func noop(context.Context, json.RawMessage) (*capability.Result, error) {
	return capability.Text("ok"), nil
}

func TestRegisterRejectsDuplicates(t *testing.T) {
	reg := capability.NewRegistry()
	tool := capability.Tool{Name: "read_file", Source: capability.SourceHost}
	if err := reg.Register(tool, noop); err != nil {
		t.Fatal(err)
	}
	// Tool identity is the name; swapping the implementation underneath a
	// live session would change what the model calls.
	if err := reg.Register(tool, noop); !errors.Is(err, capability.ErrDuplicateTool) {
		t.Fatalf("duplicate = %v, want ErrDuplicateTool", err)
	}
	if err := reg.Register(capability.Tool{Name: "no_handler"}, nil); !errors.Is(err, capability.ErrNoHandler) {
		t.Fatalf("missing handler = %v, want ErrNoHandler", err)
	}
	if err := reg.Register(capability.Tool{}, noop); err == nil {
		t.Fatal("empty name accepted")
	}
}

func TestListIsSortedAndStable(t *testing.T) {
	reg := capability.NewRegistry()
	for _, name := range []string{"zzz", "aaa", "mmm"} {
		if err := reg.Register(capability.Tool{Name: name}, noop); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		got := reg.List()
		want := []string{"aaa", "mmm", "zzz"}
		for j := range want {
			if got[j].Name != want[j] {
				t.Fatalf("list = %v", []string{got[0].Name, got[1].Name, got[2].Name})
			}
		}
	}
}

func TestCallPassesArgumentsThrough(t *testing.T) {
	reg := capability.NewRegistry()
	seen := ""
	if err := reg.Register(capability.Tool{Name: "echo"}, func(_ context.Context, args json.RawMessage) (*capability.Result, error) {
		seen = string(args)
		return capability.Text("done"), nil
	}); err != nil {
		t.Fatal(err)
	}
	res, err := reg.Call(context.Background(), "echo", json.RawMessage(`{"nested":{"n":1},"extra":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if seen != `{"nested":{"n":1},"extra":true}` {
		t.Fatalf("handler saw %q; arguments must not be rewritten", seen)
	}
	if res.IsError || res.Content[0].Text != "done" {
		t.Fatalf("result = %+v", res)
	}
}

func TestCallUnknownTool(t *testing.T) {
	reg := capability.NewRegistry()
	if _, err := reg.Call(context.Background(), "nope", nil); !errors.Is(err, capability.ErrUnknownTool) {
		t.Fatalf("unknown tool = %v, want ErrUnknownTool", err)
	}
}

func TestNilResultBecomesEmptyText(t *testing.T) {
	reg := capability.NewRegistry()
	if err := reg.Register(capability.Tool{Name: "silent"}, func(context.Context, json.RawMessage) (*capability.Result, error) {
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	res, err := reg.Call(context.Background(), "silent", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Content) != 1 || res.Content[0].Type != "text" {
		t.Fatalf("result = %+v", res)
	}
}

func TestUnregisterSourceRevokesADefinition(t *testing.T) {
	reg := capability.NewRegistry()
	for i := 0; i < 3; i++ {
		name := fmt.Sprintf("agent_tool_%d", i)
		if err := reg.Register(capability.Tool{Name: name, Source: capability.SourceAgent}, noop); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Register(capability.Tool{Name: "host_tool", Source: capability.SourceHost}, noop); err != nil {
		t.Fatal(err)
	}
	if n := reg.UnregisterSource(capability.SourceAgent); n != 3 {
		t.Fatalf("revoked %d tools, want 3", n)
	}
	if reg.Len() != 1 {
		t.Fatalf("remaining = %d, want 1", reg.Len())
	}
	if _, ok := reg.Get("host_tool"); !ok {
		t.Fatal("host tool was revoked with the definition")
	}
	// Idempotent: unload paths run more than once.
	if n := reg.UnregisterSource(capability.SourceAgent); n != 0 {
		t.Fatalf("second revoke = %d, want 0", n)
	}
	reg.Unregister("does-not-exist")
}

func TestGuardRefusesBeforeTheHandler(t *testing.T) {
	reg := capability.NewRegistry()
	called := false
	if err := reg.Register(capability.Tool{Name: "github__create"}, func(context.Context, json.RawMessage) (*capability.Result, error) {
		called = true
		return capability.Text("nope"), nil
	}); err != nil {
		t.Fatal(err)
	}
	reg.SetGuard(func(_ context.Context, name string, _ json.RawMessage) error {
		if name == "github__create" {
			return errors.New("refused")
		}
		return nil
	})
	if _, err := reg.Call(context.Background(), "github__create", nil); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("call = %v, want refused", err)
	}
	if called {
		t.Fatal("handler ran after the guard refused")
	}
}

func TestResultHelpers(t *testing.T) {
	if r := capability.Errorf("bad %d", 7); !r.IsError || r.Content[0].Text != "bad 7" {
		t.Fatalf("Errorf = %+v", r)
	}
	if r := capability.Text("x"); r.IsError {
		t.Fatal("Text marked as error")
	}
}
