package calculator

// Add returns a+b.
func Add(a, b float64) float64 { return a + b }

// Divide returns a/b and rejects a zero divisor.
func Divide(a, b float64) (float64, error) {
	if b == 0 {
		return 0, ErrDivideByZero
	}
	return a / b, nil
}

// Clamp bounds value to [low, high].
func Clamp(value, low, high float64) float64 {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

// ErrDivideByZero is returned for an invalid division.
var ErrDivideByZero = &calculatorError{"divide by zero"}

type calculatorError struct{ message string }

func (e *calculatorError) Error() string { return e.message }
