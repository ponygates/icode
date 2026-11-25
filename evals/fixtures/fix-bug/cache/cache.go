package cache

import "time"

// IsExpired reports whether now is at or after the expiry instant.
func IsExpired(now, expires time.Time) bool {
	return now.After(expires)
}
