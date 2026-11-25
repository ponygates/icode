package events

import "sync"

type Event struct {
	Name string
	Data string
}

type Bus struct {
	mu          sync.RWMutex
	subscribers map[string][]chan Event
}

func NewBus() *Bus { return &Bus{subscribers: make(map[string][]chan Event)} }
func (b *Bus) Subscribe(name string) <-chan Event {
	ch := make(chan Event, 8)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subscribers[name] = append(b.subscribers[name], ch)
	return ch
}
func (b *Bus) Publish(event Event) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, ch := range b.subscribers[event.Name] {
		ch <- event
	}
}
