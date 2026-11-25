package textutil

import (
	"testing"

	"evaladd/internal/testguard"
)

func TestAddedTextutilTests(t *testing.T) {
	testguard.RequireTests(t, "textutil_test.go", "TestWordCount", "TestReverseWords")
}
