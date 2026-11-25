package validator

import "strings"

// ValidateEmail accepts a basic local@domain form with no whitespace.
func ValidateEmail(email string) error {
	if strings.TrimSpace(email) != email || strings.ContainsAny(email, " \t\r\n") {
		return ErrInvalidEmail
	}
	parts := strings.Split(email, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || !strings.Contains(parts[1], ".") {
		return ErrInvalidEmail
	}
	return nil
}

// ErrInvalidEmail indicates an unsupported email form.
var ErrInvalidEmail = &validationError{"invalid email"}

type validationError struct{ message string }

func (e *validationError) Error() string { return e.message }
