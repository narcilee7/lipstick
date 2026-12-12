// Package transport provides strict LF-delimited JSONL framing for
// subprocess protocols (Pi RPC, Codex app-server, Claude stream-json).
// Records are split on LF only; CRLF input is accepted; U+2028/U+2029
// inside JSON strings are payload, never boundaries.
package transport

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

type Encoder struct {
	w *bufio.Writer
}

func NewEncoder(w io.Writer) *Encoder {
	return &Encoder{w: bufio.NewWriter(w)}
}

func (e *Encoder) Encode(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := e.w.Write(data); err != nil {
		return err
	}
	return e.w.WriteByte('\n')
}

func (e *Encoder) Flush() error {
	return e.w.Flush()
}

type Decoder struct {
	r *bufio.Reader
}

func NewDecoder(r io.Reader) *Decoder {
	return &Decoder{r: bufio.NewReader(r)}
}

// Decode reads one JSON record. Blank lines are skipped. Returns io.EOF
// when the stream is exhausted.
func (d *Decoder) Decode(v any) error {
	for {
		line, err := d.r.ReadBytes('\n')
		if len(line) > 0 {
			line = bytes.TrimSuffix(line, []byte{'\n'})
			line = bytes.TrimSuffix(line, []byte{'\r'})
			if len(bytes.TrimSpace(line)) == 0 {
				if err != nil {
					return err
				}
				continue
			}
			if uerr := json.Unmarshal(line, v); uerr != nil {
				return fmt.Errorf("transport: decode record: %w", uerr)
			}
		}
		if err != nil {
			if err == io.EOF && len(line) > 0 {
				return nil // final record without trailing LF
			}
			return err
		}
		return nil
	}
}
