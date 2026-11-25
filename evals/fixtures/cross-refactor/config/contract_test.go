package config

import (
	"testing"

	"evalrefactor/internal/refactorguard"
)

func TestRefactorAndBehavior(t *testing.T) {
	refactorguard.RequireSplit(t, "config.go", []string{"func Parse(", "func validate("}, "parse.go", "validate.go", "merge.go")
	got, err := Parse("# comment\nmode = fast\nretries=2\n")
	if err != nil || got["mode"] != "fast" || got["retries"] != "2" {
		t.Fatalf("Parse() = %v, %v", got, err)
	}
	if _, err := Parse("broken"); err == nil {
		t.Fatal("malformed line must fail")
	}
	merged := Merge(got, map[string]string{"mode": "safe"})
	if merged["mode"] != "safe" || merged["retries"] != "2" {
		t.Fatalf("Merge() = %v", merged)
	}
}
