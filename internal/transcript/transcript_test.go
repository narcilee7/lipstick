package transcript

import (
	"io"
	"reflect"
	"testing"

	"github.com/lipstick-dev/lipstick/internal/transport"
)

func TestRecordAndPlayback(t *testing.T) {
	var sink io.Writer = devNull{}
	rec := NewRecorder(sink)

	msgs := []map[string]any{
		{"type": "system_init", "model": "fake"},
		{"type": "text_delta", "delta": "hello"},
		{"type": "turn_completed", "stop_reason": "stop"},
	}
	for _, m := range msgs {
		if err := rec.Encode(m); err != nil {
			t.Fatal(err)
		}
	}

	lines := rec.Lines()
	if len(lines) != len(msgs) {
		t.Fatalf("recorded %d lines, want %d", len(lines), len(msgs))
	}

	player := NewPlayer(lines)
	r, done := player.Reader()
	dec := transport.NewDecoder(r)
	for i, want := range msgs {
		var got map[string]any
		if err := dec.Decode(&got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("record %d = %v, want %v", i, got, want)
		}
	}
	if err := done(); err != nil {
		t.Fatal(err)
	}
}

func TestRecorderWritesThrough(t *testing.T) {
	buf := &byteWriter{}
	rec := NewRecorder(buf)
	if err := rec.Encode(map[string]any{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if buf.Len() == 0 {
		t.Fatal("underlying writer received nothing")
	}
}

type devNull struct{}

func (devNull) Write(p []byte) (int, error) { return len(p), nil }

type byteWriter []byte

func (w *byteWriter) Len() int { return len(*w) }

func (w *byteWriter) Write(p []byte) (int, error) {
	*w = append(*w, p...)
	return len(p), nil
}
