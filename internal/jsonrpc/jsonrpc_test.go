package jsonrpc

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"
)

// testServer answers "echo" calls and initiates a "serverRequest/approval"
// towards the client after "ask" is called.
func TestCallNotifyAndServerInitiatedRequest(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	// server side (raw, speaks the wire protocol)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		dec := newTestDecoder(serverConn)
		for {
			var msg wireMessage
			if err := dec.Decode(&msg); err != nil {
				return
			}
			switch {
			case msg.Method == "echo":
				respond(serverConn, msg.ID, mustMarshal(map[string]any{"ok": true}))
			case msg.Method == "notify-only":
				// no response expected
			case msg.Method == "ask":
				// server-initiated request with string id (Codex approval shape)
				writeRaw(serverConn, `{"id":"sreq-1","method":"serverRequest/approval","params":{"command":"rm -rf dist/"}}`)
				respond(serverConn, msg.ID, mustMarshal(map[string]any{"asked": true}))
			}
		}
	}()

	approvalCh := make(chan json.RawMessage, 1)
	h := HandlerFunc(func(ctx context.Context, id ID, method string, params json.RawMessage) (any, error) {
		if method == "serverRequest/approval" {
			approvalCh <- params
			return map[string]any{"decision": "accept"}, nil
		}
		return nil, &Error{Code: -32601, Message: "method not found"}
	})

	c := NewConn(clientConn, clientConn, h)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	res, err := c.Call(ctx, "echo", map[string]any{"x": 1})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]bool
	if err := json.Unmarshal(res, &out); err != nil || !out["ok"] {
		t.Fatalf("result = %s, err = %v", res, err)
	}

	if err := c.Notify("notify-only", nil); err != nil {
		t.Fatal(err)
	}

	if _, err := c.Call(ctx, "ask", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case params := <-approvalCh:
		var p map[string]string
		if err := json.Unmarshal(params, &p); err != nil || p["command"] != "rm -rf dist/" {
			t.Fatalf("approval params = %s", params)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server-initiated request not received")
	}
}

// Peers may omit the "jsonrpc" envelope field (Codex app-server does).
func TestInboundWithoutEnvelopeField(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	go func() {
		dec := newTestDecoder(serverConn)
		var msg wireMessage
		if err := dec.Decode(&msg); err != nil {
			return
		}
		// reply without "jsonrpc":"2.0"
		writeRaw(serverConn, `{"id":`+string(msg.ID)+`,"result":{"pong":true}}`)
	}()

	c := NewConn(clientConn, clientConn, HandlerFunc(
		func(context.Context, ID, string, json.RawMessage) (any, error) { return nil, nil },
	))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	res, err := c.Call(ctx, "ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]bool
	if err := json.Unmarshal(res, &out); err != nil || !out["pong"] {
		t.Fatalf("result = %s, err = %v", res, err)
	}
}

func TestCallErrorPropagates(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	go func() {
		dec := newTestDecoder(serverConn)
		var msg wireMessage
		if err := dec.Decode(&msg); err != nil {
			return
		}
		writeRaw(serverConn, `{"id":`+string(msg.ID)+`,"error":{"code":-32001,"message":"overloaded"}}`)
	}()

	c := NewConn(clientConn, clientConn, HandlerFunc(
		func(context.Context, ID, string, json.RawMessage) (any, error) { return nil, nil },
	))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, err := c.Call(ctx, "anything", nil)
	var rpcErr *Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32001 {
		t.Fatalf("err = %v", err)
	}
}
