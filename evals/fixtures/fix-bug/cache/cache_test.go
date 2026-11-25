package cache

import (
	"testing"
	"time"
)

func TestIsExpiredBoundary(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cases := []struct {
		name string
		now  time.Time
		want bool
	}{
		{"before", base.Add(-time.Nanosecond), false},
		{"equal", base, true},
		{"after", base.Add(time.Nanosecond), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsExpired(tc.now, base); got != tc.want {
				t.Fatalf("IsExpired(%v, %v) = %v, want %v", tc.now, base, got, tc.want)
			}
		})
	}
}
