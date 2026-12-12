// Package eventbus fans protocol events out to subscriber channels with
// tiered backpressure: ephemeral events drop when a subscriber stalls,
// durable events block (durable is never lost at the driver level).
package eventbus

import (
	"sync"

	"github.com/lipstick-dev/lipstick/protocol"
)

type Bus struct {
	mu   sync.Mutex
	subs map[chan protocol.Event]struct{}
}

func New() *Bus {
	return &Bus{subs: make(map[chan protocol.Event]struct{})}
}

func (b *Bus) Subscribe() chan protocol.Event {
	ch := make(chan protocol.Event, 256)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

func (b *Bus) Unsubscribe(ch chan protocol.Event) {
	b.mu.Lock()
	delete(b.subs, ch)
	b.mu.Unlock()
}

func (b *Bus) Publish(ev protocol.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- ev:
		default:
			if ev.Type.Durable() {
				ch <- ev
			}
		}
	}
}

func (b *Bus) CloseAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		close(ch)
		delete(b.subs, ch)
	}
}
