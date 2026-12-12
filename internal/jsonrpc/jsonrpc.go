// Package jsonrpc implements newline-delimited JSON-RPC 2.0 with support
// for server-initiated requests (approval flows). Inbound peers that omit
// the "jsonrpc" envelope field (Codex app-server) are tolerated; outbound
// messages always carry it.
package jsonrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/lipstick-dev/lipstick/internal/transport"
)

type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("jsonrpc: %d: %s", e.Code, e.Message) }

// Handler serves server-initiated requests and inbound notifications.
type Handler interface {
	HandleRequest(ctx context.Context, id ID, method string, params json.RawMessage) (any, error)
	HandleNotification(ctx context.Context, method string, params json.RawMessage)
}

// HandlerFunc adapts a function for HandleRequest-only use.
type HandlerFunc func(ctx context.Context, id ID, method string, params json.RawMessage) (any, error)

func (f HandlerFunc) HandleRequest(ctx context.Context, id ID, method string, params json.RawMessage) (any, error) {
	return f(ctx, id, method, params)
}

func (HandlerFunc) HandleNotification(context.Context, string, json.RawMessage) {}

// ID is a request identifier (string or int64 on the wire).
type ID struct {
	raw string
}

func (id ID) String() string { return id.raw }

type wireMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

type pendingCall struct {
	ch chan callResult
}

type callResult struct {
	result json.RawMessage
	err    error
}

type Conn struct {
	enc *transport.Encoder
	h   Handler

	mu      sync.Mutex
	pending map[string]pendingCall
	nextID  atomic.Int64

	// writeMu serializes all writes to enc: Call runs on the caller's
	// goroutine while Respond/readLoop replies run on the reader goroutine.
	// transport.Encoder is a bufio.Writer and is not safe for concurrent use.
	writeMu sync.Mutex

	done chan struct{}
	once sync.Once
}

func NewConn(r io.Reader, w io.Writer, h Handler) *Conn {
	c := &Conn{
		enc:     transport.NewEncoder(w),
		h:       h,
		pending: make(map[string]pendingCall),
		done:    make(chan struct{}),
	}
	go c.readLoop(r)
	return c
}

// Call invokes method and waits for the response. The context only bounds
// the wait; an in-flight request is not canceled on the wire.
func (c *Conn) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	key := normalizeID(mustMarshal(id))

	ch := make(chan callResult, 1)
	c.mu.Lock()
	c.pending[key] = pendingCall{ch: ch}
	c.mu.Unlock()

	msg := wireMessage{JSONRPC: "2.0", ID: mustMarshal(id), Method: method}
	if params != nil {
		msg.Params = mustMarshal(params)
	}
	if err := c.send(msg); err != nil {
		c.removePending(key)
		return nil, err
	}

	select {
	case res := <-ch:
		return res.result, res.err
	case <-ctx.Done():
		c.removePending(key)
		return nil, ctx.Err()
	case <-c.done:
		c.removePending(key)
		return nil, io.EOF
	}
}

// Notify sends a one-way notification.
func (c *Conn) Notify(method string, params any) error {
	msg := wireMessage{JSONRPC: "2.0", Method: method}
	if params != nil {
		msg.Params = mustMarshal(params)
	}
	return c.send(msg)
}

// Respond answers a server-initiated request.
func (c *Conn) Respond(id ID, result any, rpcErr *Error) error {
	msg := wireMessage{JSONRPC: "2.0", ID: json.RawMessage(id.raw)}
	if rpcErr != nil {
		msg.Error = rpcErr
	} else {
		msg.Result = mustMarshal(result)
	}
	return c.send(msg)
}

func (c *Conn) send(msg wireMessage) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.enc.Encode(msg); err != nil {
		return err
	}
	return c.enc.Flush()
}

func (c *Conn) readLoop(r io.Reader) {
	dec := transport.NewDecoder(r)
	defer c.once.Do(func() { close(c.done) })
	for {
		var msg wireMessage
		if err := dec.Decode(&msg); err != nil {
			return
		}
		switch {
		case msg.ID != nil && msg.Method != "":
			// server-initiated request; the handler's return value is the response
			go func() {
				result, err := c.h.HandleRequest(context.Background(), ID{raw: string(msg.ID)}, msg.Method, msg.Params)
				var rpcErr *Error
				if err != nil {
					rpcErr = &Error{Code: -32000, Message: err.Error()}
					var e *Error
					if errors.As(err, &e) {
						rpcErr = e
					}
				}
				// Write errors mean the peer is gone; readLoop observes the
				// closed stream and tears the connection down.
				_ = c.Respond(ID{raw: string(msg.ID)}, result, rpcErr)
			}()
		case msg.ID != nil:
			// response to one of our calls
			c.mu.Lock()
			p, ok := c.pending[normalizeID(msg.ID)]
			if ok {
				delete(c.pending, normalizeID(msg.ID))
			}
			c.mu.Unlock()
			if ok {
				res := callResult{result: msg.Result}
				if msg.Error != nil {
					res.err = msg.Error
				}
				p.ch <- res
			}
		default:
			c.h.HandleNotification(context.Background(), msg.Method, msg.Params)
		}
	}
}

func (c *Conn) removePending(key string) {
	c.mu.Lock()
	delete(c.pending, key)
	c.mu.Unlock()
}

func mustMarshal(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

// normalizeID compares request/response ids across string and numeric
// wire encodings ("3" == 3).
func normalizeID(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return "s:" + s
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return fmt.Sprintf("n:%v", f)
	}
	return string(raw)
}
