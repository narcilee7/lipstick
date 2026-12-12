package conformance_test

// Transcript matrix: the real drivers run against a scripted engine (this test
// binary re-executed in helper mode, speaking the engine's wire format). It
// proves the driver's decode path and the canonical contract together, without
// requiring the actual CLI to be installed or authenticated.
//
// Claude is not in the matrix yet: its control handshake is being reworked in
// this tree; its package tests cover the current frames.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/harness/claude"
	"github.com/lipstick-dev/lipstick/harness/codex"
	"github.com/lipstick-dev/lipstick/harness/conformance"
	"github.com/lipstick-dev/lipstick/harness/pi"
	"github.com/lipstick-dev/lipstick/protocol"
)

const helperEnv = "LIPSTICK_CONFORMANCE_ENGINE"

func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "pi":
		os.Exit(piHelper())
	case "codex":
		os.Exit(codexHelper())
	case "claude":
		os.Exit(claudeHelper())
	}
	os.Exit(m.Run())
}

func wantVersion() bool {
	for _, a := range os.Args[1:] {
		if a == "--version" {
			return true
		}
	}
	return false
}

// piHelper speaks Pi's JSONL RPC: one prompt in, a delta and agent_end out.
func piHelper() int {
	if wantVersion() {
		fmt.Println("pi 0.0.0-conformance")
		return 0
	}
	dec := json.NewDecoder(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	send := func(v any) { _ = enc.Encode(v) }
	for {
		var cmd map[string]any
		if err := dec.Decode(&cmd); err != nil {
			return 0
		}
		id, _ := cmd["id"].(string)
		switch cmd["type"] {
		case "get_commands":
			send(map[string]any{"id": id, "type": "response", "command": "get_commands", "success": true, "data": map[string]any{"commands": []any{}}})
		case "prompt":
			send(map[string]any{"id": id, "type": "response", "command": "prompt", "success": true, "data": map[string]any{"disposition": "started"}})
			send(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": "pong"}})
			send(map[string]any{"type": "agent_end"})
			send(map[string]any{"type": "agent_settled"})
		}
	}
}

// codexHelper speaks the app-server's JSON-RPC (plain object stream).
func codexHelper() int {
	if wantVersion() {
		fmt.Println("codex 0.0.0-conformance")
		return 0
	}
	dec := json.NewDecoder(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	reply := func(id json.RawMessage, result any) {
		_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	notify := func(method string, params any) {
		_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	}
	for {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := dec.Decode(&msg); err != nil {
			return 0
		}
		switch msg.Method {
		case "initialize":
			reply(msg.ID, map[string]any{"serverInfo": map[string]any{"name": "conformance", "version": "0.0.0-conformance"}})
		case "initialized":
			// notification
		case "thread/start":
			reply(msg.ID, map[string]any{"thread": map[string]any{"id": "thr_conformance", "cwd": "/tmp"}})
		case "turn/start":
			reply(msg.ID, map[string]any{})
			notify("turn/started", map[string]any{"threadId": "thr_conformance", "turn": map[string]any{"id": "turn_1"}})
			notify("item/agentMessage/delta", map[string]any{"itemId": "item_1", "delta": "pong"})
			notify("turn/completed", map[string]any{"turn": map[string]any{"id": "turn_1", "status": "completed"}})
		case "turn/interrupt":
			reply(msg.ID, map[string]any{})
		}
	}
}

// claudeHelper speaks stream-json NDJSON plus the control channel the driver
// declares. It answers the host initialize, then runs one scripted turn.
func claudeHelper() int {
	if wantVersion() {
		fmt.Println("0.0.0-conformance (Claude Code)")
		return 0
	}
	dec := json.NewDecoder(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	send := func(v any) { _ = enc.Encode(v) }
	started := false
	for {
		var msg struct {
			Type      string          `json:"type"`
			RequestID string          `json:"request_id"`
			Request   json.RawMessage `json:"request"`
		}
		if err := dec.Decode(&msg); err != nil {
			return 0
		}
		switch msg.Type {
		case "control_request":
			send(map[string]any{
				"type": "control_response",
				"response": map[string]any{
					"subtype":    "success",
					"request_id": msg.RequestID,
					"response":   map[string]any{},
				},
			})
		case "user":
			if started {
				continue
			}
			started = true
			send(map[string]any{"type": "system", "subtype": "init", "session_id": "sess_conformance", "model": "conformance"})
			send(map[string]any{"type": "assistant", "message": map[string]any{
				"role":    "assistant",
				"content": []any{map[string]any{"type": "text", "text": "pong"}},
			}})
			send(map[string]any{"type": "result", "subtype": "success", "session_id": "sess_conformance",
				"usage": map[string]any{"input_tokens": 10, "output_tokens": 3}, "total_cost_usd": 0})
		}
	}
}

// TestTranscriptMatrix runs the shared provider suite through the real drivers
// and the scripted engines above.
func TestTranscriptMatrix(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		provider func() harness.Provider
	}{
		{"pi", func() harness.Provider { return pi.New(pi.Options{Path: self}) }},
		{"codex", func() harness.Provider { return codex.New(codex.Options{Path: self}) }},
		{"claude", func() harness.Provider { return claude.New(claude.Options{Path: self}) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(helperEnv, tc.name)
			conformance.RunProviderSuite(t, tc.provider())

			// The scripted engine names its version; the driver must report
			// that same version in system_init (probe for Pi, handshake for
			// Codex). A transcript that pairs with the wrong engine version is
			// the failure mode version pins exist to catch.
			events := runMatrixTurn(t, tc.provider())
			var version string
			sawDelta := false
			for _, ev := range events {
				if ev.Type == protocol.EventSystemInit {
					if p, ok := protocol.PayloadAs[protocol.SystemInitPayload](ev); ok {
						version = p.HarnessVersion
					}
				}
				if ev.Type == protocol.EventTextDelta {
					if p, ok := protocol.PayloadAs[protocol.TextDeltaPayload](ev); ok && strings.Contains(p.Delta, "pong") {
						sawDelta = true
					}
				}
			}
			if !strings.Contains(version, "0.0.0-conformance") {
				t.Fatalf("system_init version = %q, want the scripted engine version", version)
			}
			if !sawDelta {
				t.Fatal("decoded text delta missing from the run")
			}
		})
	}
}

func runMatrixTurn(t *testing.T, provider harness.Provider) []protocol.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20_000_000_000)
	defer cancel()
	rt, err := provider.Start(ctx, harness.RuntimeSpec{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close(context.Background()) }()
	sess, err := rt.NewSession(ctx, harness.SessionSpec{ID: "matrix", Name: "matrix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close(context.Background()) }()
	run, err := sess.Run(ctx, protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: "matrix"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	var events []protocol.Event
	for ev := range run.Events() {
		events = append(events, ev)
	}
	if _, err := run.Wait(); err != nil {
		t.Fatal(err)
	}
	return events
}
