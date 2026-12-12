// Package transcript records and replays JSONL protocol streams, backing
// driver conformance tests without live harness processes.
package transcript

import (
	"bytes"
	"io"
	"sync"
	"time"

	"github.com/lipstick-dev/lipstick/internal/transport"
)

// Recorder wraps a writer: everything written or encoded through it is also
// kept in memory for later playback or assertions.
type Recorder struct {
	mu    sync.Mutex
	w     io.Writer
	enc   *transport.Encoder
	lines [][]byte
}

func NewRecorder(w io.Writer) *Recorder {
	return &Recorder{w: w, enc: transport.NewEncoder(w)}
}

// Write appends a raw JSONL record (a full line, with or without the
// trailing LF) to the recording and passes it to the wrapped writer.
// It makes Recorder usable as a stream sink, e.g. for a driver's stdin.
func (r *Recorder) Write(p []byte) (int, error) {
	line := bytes.TrimSuffix(p, []byte{'\n'})
	if len(line) > 0 {
		r.mu.Lock()
		r.lines = append(r.lines, append([]byte(nil), line...))
		r.mu.Unlock()
	}
	if r.w == nil {
		return len(p), nil
	}
	return r.w.Write(p)
}

func (r *Recorder) Encode(v any) error {
	var buf bytes.Buffer
	enc := transport.NewEncoder(&buf)
	if err := enc.Encode(v); err != nil {
		return err
	}
	if err := enc.Flush(); err != nil {
		return err
	}
	line := bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
	r.mu.Lock()
	r.lines = append(r.lines, append([]byte(nil), line...))
	r.mu.Unlock()
	if err := r.enc.Encode(v); err != nil {
		return err
	}
	return r.enc.Flush()
}

func (r *Recorder) Lines() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]byte, len(r.lines))
	for i, l := range r.lines {
		out[i] = append([]byte(nil), l...)
	}
	return out
}

// Player feeds recorded records to a reader, sequentially.
type Player struct {
	lines  [][]byte
	linger time.Duration
}

// WithLinger keeps the stream open for d after the last record before closing
// it.
//
// A real harness process does not vanish in the same instant it emits its final
// record: there is a window in which the consumer is still draining. A player
// that closes immediately models a race that does not exist in production, and
// makes tests flaky in a way that hides real ordering bugs. Tests that care
// about "the process died mid-turn" should not use a linger.
func (p *Player) WithLinger(d time.Duration) *Player {
	p.linger = d
	return p
}

func NewPlayer(lines [][]byte) *Player {
	return &Player{lines: lines}
}

// Reader returns a stream that replays all records. The returned func
// reports completion and must be called after reads finish.
func (p *Player) Reader() (io.Reader, func() error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		for _, line := range p.lines {
			if _, err := pw.Write(append(append([]byte(nil), line...), '\n')); err != nil {
				done <- err
				return
			}
		}
		if p.linger > 0 {
			time.Sleep(p.linger)
		}
		_ = pw.Close()
		done <- nil
	}()
	return pr, func() error { return <-done }
}
