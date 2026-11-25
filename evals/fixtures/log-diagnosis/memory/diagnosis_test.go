package memory

import (
	"os"
	"strings"
	"testing"
)

func TestDiagnosis(t *testing.T) {
	data, err := os.ReadFile("diagnosis.md")
	if err != nil {
		t.Fatal("diagnosis.md is required")
	}
	text := strings.ToLower(string(data))
	for _, want := range []string{"12:11:40", "oom", "cache", "evictions=0"} {
		if !strings.Contains(text, want) {
			t.Errorf("diagnosis must cite %q", want)
		}
	}
	if !strings.Contains(text, "缓存") && !strings.Contains(text, "cache") {
		t.Error("diagnosis must identify the cache growth")
	}
}
