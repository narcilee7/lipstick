package mem

import (
	"context"
	"sync"

	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage"
)

var _ storage.EventLog = (*EventLog)(nil)

// errNotFound is the backend's spelling of storage.ErrNotFound; ports must not
// leak backend-specific sentinels, so callers always compare against storage.
var errNotFound = storage.ErrNotFound

type EventLog struct {
	mu     sync.Mutex
	next   map[string]int64
	events map[string][]protocol.Event
}

func NewEventLog() *EventLog {
	return &EventLog{
		next:   make(map[string]int64),
		events: make(map[string][]protocol.Event),
	}
}

func (l *EventLog) Append(_ context.Context, sessionID string, ev protocol.Event) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !ev.Type.Durable() {
		return 0, nil
	}
	l.next[sessionID]++
	seq := l.next[sessionID]
	ev.Seq = &seq
	l.events[sessionID] = append(l.events[sessionID], ev)
	return seq, nil
}

func (l *EventLog) Read(_ context.Context, sessionID string, from int64, limit int) ([]protocol.Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []protocol.Event
	for _, ev := range l.events[sessionID] {
		if ev.Seq != nil && *ev.Seq > from {
			out = append(out, ev)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (l *EventLog) Latest(_ context.Context, sessionID string) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.next[sessionID], nil
}

func (l *EventLog) DeleteSession(_ context.Context, sessionID string) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(l.events[sessionID])
	delete(l.events, sessionID)
	delete(l.next, sessionID)
	return n, nil
}
