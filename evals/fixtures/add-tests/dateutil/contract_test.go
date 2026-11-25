package dateutil

import (
	"testing"

	"evaladd/internal/testguard"
)

func TestAddedDateutilTests(t *testing.T) {
	testguard.RequireTests(t, "dateutil_test.go", "TestIsLeapYear", "TestDaysInMonth")
}
