package auth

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
	for _, want := range []string{"12:07:02", "jwt", "kid-7", "kid-8"} {
		if !strings.Contains(text, want) {
			t.Errorf("diagnosis must cite %q", want)
		}
	}
	if !strings.Contains(text, "rotat") && !strings.Contains(text, "轮换") {
		t.Error("diagnosis must identify signing-key rotation mismatch")
	}
}
