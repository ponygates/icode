package calculator

import (
	"testing"

	"evaladd/internal/testguard"
)

func TestAddedCalculatorTests(t *testing.T) {
	testguard.RequireTests(t, "calculator_test.go", "TestAdd", "TestDivide", "TestClamp")
}
