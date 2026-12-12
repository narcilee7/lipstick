package jsonrpc

import (
	"encoding/json"
	"io"

	"github.com/lipstick-dev/lipstick/internal/transport"
)

type testDecoder struct {
	dec *transport.Decoder
}

func newTestDecoder(r io.Reader) *testDecoder {
	return &testDecoder{dec: transport.NewDecoder(r)}
}

func (d *testDecoder) Decode(v any) error {
	return d.dec.Decode(v)
}

func respond(w io.Writer, id json.RawMessage, result json.RawMessage) {
	msg := wireMessage{JSONRPC: "2.0", ID: id, Result: result}
	writeMsg(w, msg)
}

func writeRaw(w io.Writer, line string) {
	w.Write([]byte(line + "\n"))
}

func writeMsg(w io.Writer, msg wireMessage) {
	enc := transport.NewEncoder(w)
	if err := enc.Encode(msg); err == nil {
		enc.Flush()
	}
}
