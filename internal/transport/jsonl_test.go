package transport

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	if err := enc.Encode(map[string]any{"type": "hello", "n": 1}); err != nil {
		t.Fatal(err)
	}
	if err := enc.Flush(); err != nil {
		t.Fatal(err)
	}

	dec := NewDecoder(&buf)
	var got map[string]any
	if err := dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["type"] != "hello" || got["n"] != float64(1) {
		t.Fatalf("got %v", got)
	}
	if err := dec.Decode(&got); !errors.Is(err, io.EOF) {
		t.Fatalf("second decode err = %v, want EOF", err)
	}
}

// U+2028 and U+2029 are valid inside JSON strings and must not act as
// record boundaries (the Node readline trap).
func TestUnicodeLineSeparatorsInPayload(t *testing.T) {
	payload := "line1\u2028line2\u2029line3"
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	if err := enc.Encode(map[string]any{"text": payload}); err != nil {
		t.Fatal(err)
	}
	if err := enc.Encode(map[string]any{"text": "second"}); err != nil {
		t.Fatal(err)
	}
	if err := enc.Flush(); err != nil {
		t.Fatal(err)
	}

	dec := NewDecoder(&buf)
	var first, second map[string]string
	if err := dec.Decode(&first); err != nil {
		t.Fatal(err)
	}
	if err := dec.Decode(&second); err != nil {
		t.Fatal(err)
	}
	if first["text"] != payload {
		t.Fatalf("first record corrupted: %q", first["text"])
	}
	if second["text"] != "second" {
		t.Fatalf("second record = %q", second["text"])
	}
}

func TestCRLFTolerance(t *testing.T) {
	in := strings.NewReader("{\"a\":1}\r\n{\"a\":2}\r\n")
	dec := NewDecoder(in)
	var v struct {
		A int `json:"a"`
	}
	if err := dec.Decode(&v); err != nil || v.A != 1 {
		t.Fatalf("first: v=%+v err=%v", v, err)
	}
	if err := dec.Decode(&v); err != nil || v.A != 2 {
		t.Fatalf("second: v=%+v err=%v", v, err)
	}
}

func TestBlankLinesSkipped(t *testing.T) {
	in := strings.NewReader("\n{\"a\":1}\n\n{\"a\":2}\n")
	dec := NewDecoder(in)
	var v struct {
		A int `json:"a"`
	}
	if err := dec.Decode(&v); err != nil || v.A != 1 {
		t.Fatalf("first: v=%+v err=%v", v, err)
	}
	if err := dec.Decode(&v); err != nil || v.A != 2 {
		t.Fatalf("second: v=%+v err=%v", v, err)
	}
}

func TestFinalRecordWithoutLF(t *testing.T) {
	in := strings.NewReader("{\"a\":1}")
	dec := NewDecoder(in)
	var v struct {
		A int `json:"a"`
	}
	if err := dec.Decode(&v); err != nil || v.A != 1 {
		t.Fatalf("v=%+v err=%v", v, err)
	}
}
