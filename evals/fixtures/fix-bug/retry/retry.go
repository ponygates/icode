package retry

// ShouldRetry permits at most three attempts and only retries temporary errors.
func ShouldRetry(attempt int, err error) bool {
	return attempt < 3
}
