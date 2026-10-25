package greet

import "testing"

func TestGreet(t *testing.T) {
	if got, want := Greet("Ada"), "Hello, Ada!"; got != want {
		t.Fatalf("Greet(%q) = %q, want %q", "Ada", got, want)
	}
}

func TestGreetEmpty(t *testing.T) {
	if got, want := Greet(""), "Hello, !"; got != want {
		t.Fatalf("Greet(%q) = %q, want %q", "", got, want)
	}
}
