package metrics

import (
	"os"
	"strings"
	"testing"
)

func TestREADME(t *testing.T) {
	data, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal("README.md is required")
	}
	text := string(data)
	for _, want := range []string{"New", "Counter", "Observe", "label", "seconds", "```go"} {
		if !strings.Contains(text, want) {
			t.Errorf("README must document %q", want)
		}
	}
}
