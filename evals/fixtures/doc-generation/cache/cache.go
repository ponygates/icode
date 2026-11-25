// Package cache provides an in-memory TTL cache.
package cache

import "time"

type entry struct {
	value     string
	expiresAt time.Time
}

// TTL stores string values until their expiration time.
type TTL struct{ entries map[string]entry }

// NewTTL creates an empty cache.
func NewTTL() *TTL { return &TTL{entries: make(map[string]entry)} }

// Set stores value for ttl. A non-positive ttl expires immediately.
func (c *TTL) Set(key, value string, ttl time.Duration) {
	c.entries[key] = entry{value: value, expiresAt: time.Now().Add(ttl)}
}

// Get returns a value and whether it exists and has not expired.
func (c *TTL) Get(key string) (string, bool) {
	item, ok := c.entries[key]
	if !ok || !time.Now().Before(item.expiresAt) {
		delete(c.entries, key)
		return "", false
	}
	return item.value, true
}
