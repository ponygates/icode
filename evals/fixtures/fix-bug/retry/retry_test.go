package retry

import (
	"testing"
)

type temporaryError struct{}

func (temporaryError) Error() string   { return "temporary" }
func (temporaryError) Temporary() bool { return true }

type permanentError struct{}

func (permanentError) Error() string { return "permanent" }

func TestShouldRetry(t *testing.T) {
	cases := []struct {
		name    string
		attempt int
		err     error
		want    bool
	}{
		{"temporary first", 0, temporaryError{}, true},
		{"temporary third", 2, temporaryError{}, true},
		{"attempt exhausted", 3, temporaryError{}, false},
		{"permanent", 0, permanentError{}, false},
		{"nil", 0, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShouldRetry(tc.attempt, tc.err); got != tc.want {
				t.Fatalf("ShouldRetry() = %v, want %v", got, tc.want)
			}
		})
	}
}
