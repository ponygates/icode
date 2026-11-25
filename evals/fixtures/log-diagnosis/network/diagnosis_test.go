package network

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
	for _, want := range []string{"12:15:03", "dns", "db.internal", "10.0.0.2:53"} {
		if !strings.Contains(text, want) {
			t.Errorf("diagnosis must cite %q", want)
		}
	}
	if !strings.Contains(text, "dns") {
		t.Error("diagnosis must identify DNS resolution failure rather than a database query error")
	}
}
