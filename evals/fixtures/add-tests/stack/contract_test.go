package stack

import (
	"testing"

	"evaladd/internal/testguard"
)

func TestAddedStackTests(t *testing.T) {
	testguard.RequireTests(t, "stack_test.go", "TestPushPop", "TestPopEmpty", "TestLen")
}
