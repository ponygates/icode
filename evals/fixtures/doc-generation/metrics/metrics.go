// Package metrics records counters and duration observations.
package metrics

import "sync"

// Registry is a concurrency-safe in-memory metric registry.
type Registry struct {
	mu       sync.RWMutex
	counters map[string]float64
	sum      map[string]float64
	count    map[string]int
}

// New creates an empty registry.
func New() *Registry {
	return &Registry{counters: map[string]float64{}, sum: map[string]float64{}, count: map[string]int{}}
}

// Counter adds delta to the named counter.
func (r *Registry) Counter(name string, delta float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counters[name] += delta
}

// Observe records a duration in seconds for a named histogram.
func (r *Registry) Observe(name string, seconds float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sum[name] += seconds
	r.count[name]++
}
