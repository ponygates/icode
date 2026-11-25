package pipeline

import (
	"reflect"
	"testing"

	"evalrefactor/internal/refactorguard"
)

func TestRefactorAndBehavior(t *testing.T) {
	refactorguard.RequireSplit(t, "pipeline.go", []string{"func Parse(", "func Validate("}, "parse.go", "validate.go", "run.go")
	got, err := Run("a,b,c")
	if err != nil || !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("Run() = %v, %v", got, err)
	}
	if _, err := Run(""); err == nil {
		t.Fatal("empty input must fail")
	}
	if _, err := Run("a,,c"); err == nil {
		t.Fatal("blank item must fail")
	}
}
