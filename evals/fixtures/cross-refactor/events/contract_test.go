package events

import (
	"testing"

	"evalrefactor/internal/refactorguard"
)

func TestRefactorAndBehavior(t *testing.T) {
	refactorguard.RequireSplit(t, "bus.go", []string{"type Event struct"}, "event.go", "bus.go")
	bus := NewBus()
	ch := bus.Subscribe("saved")
	bus.Publish(Event{Name: "saved", Data: "42"})
	select {
	case got := <-ch:
		if got.Data != "42" {
			t.Fatalf("event = %+v", got)
		}
	default:
		t.Fatal("subscriber did not receive event")
	}
}
