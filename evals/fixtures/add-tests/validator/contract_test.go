package validator

import (
	"testing"

	"evaladd/internal/testguard"
)

func TestAddedValidatorTests(t *testing.T) {
	testguard.RequireTests(t, "validator_test.go", "TestValidateEmail")
}
