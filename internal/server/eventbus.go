// Package server: session event bus — the backbone of session roaming.
//
// Every /api/chat turn publishes its events to a shared bus while streaming
// to the initiating client. GET /api/events (optionally ?session_id=...) then
// lets ANY other surface — a second desktop window, VS Code, a phone browser —
// watch the same turn live instead of polling messages after the fact. This
// is the MVP slice of the "session roaming" milestone: global event SSE with
// multi-surface live refresh.
package server

import (
	"sync"

	"github.com/ponygates/icode/internal/types"
)

// subscriberBuffer bounds how many events a single /api/events client can lag
// behind before the bus starts dropping on it. Generous enough for a UI doing
// per-frame batching; a truly stuck client gets drops (never a block — a slow
// watcher must not stall the chat turn) and can always re-sync full history
// via GET /api/sessions/{id}/messages.
const subscriberBuffer = 128

// sessionEvent wraps a stream event with the session it belongs to, so one
// global /api/events feed can serve every surface and each client filters by
// session_id as needed.
type sessionEvent struct {
	SessionID string            `json:"session_id"`
	Event     types.StreamEvent `json:"event"`
}

// eventBus fans session events out to any number of /api/events subscribers.
// Delivery is lossy-by-design under backpressure: publish never blocks (the
// chat turn is the producer and MUST NOT be slowed by a watcher), a full
// subscriber buffer drops the event and bumps a counter the client can observe.
type eventBus struct {
	mu     sync.Mutex
	nextID int
	subs   map[int]chan sessionEvent
	// active tracks sessions with a live turn (marked on first publish of a
	// turn, cleared on its terminal event) so /api/sessions/{id}/attach can
	// report whether the session is mid-stream.
	active  map[string]bool
	dropped int64
}

func newEventBus() *eventBus {
	return &eventBus{
		subs:   map[int]chan sessionEvent{},
		active: map[string]bool{},
	}
}

// subscribe registers a new /api/events watcher and returns its feed along
// with an unsubscribe func that must be called when the watcher disconnects.
func (b *eventBus) subscribe() (<-chan sessionEvent, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	id := b.nextID
	ch := make(chan sessionEvent, subscriberBuffer)
	b.subs[id] = ch
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if c, ok := b.subs[id]; ok {
			delete(b.subs, id)
			close(c)
		}
	}
}

// publish fans one event out to every subscriber. Terminal events (done /
// error) also clear the session's active marker so attach reflects reality.
func (b *eventBus) publish(sessionID string, ev types.StreamEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if sessionID != "" && ev.Type != types.EventDone && ev.Type != types.EventError {
		b.active[sessionID] = true
	}
	if ev.Type == types.EventDone || ev.Type == types.EventError {
		delete(b.active, sessionID)
	}
	for _, ch := range b.subs {
		select {
		case ch <- sessionEvent{SessionID: sessionID, Event: ev}:
		default:
			b.dropped++
		}
	}
}

// isActive reports whether a session currently has a turn streaming through
// the bus.
func (b *eventBus) isActive(sessionID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active[sessionID]
}
