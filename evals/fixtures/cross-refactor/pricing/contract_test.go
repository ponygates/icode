package pricing

import (
	"math"
	"testing"

	"evalrefactor/internal/refactorguard"
)

func TestRefactorAndBehavior(t *testing.T) {
	refactorguard.RequireSplit(t, "checkout.go", []string{"func discount(", "func tax("}, "discount.go", "tax.go")
	if got := Total(50); math.Abs(got-54) > 0.0001 {
		t.Fatalf("Total(50) = %v, want 54", got)
	}
	if got := Total(100); math.Abs(got-97.2) > 0.0001 {
		t.Fatalf("Total(100) = %v, want 97.2", got)
	}
}
