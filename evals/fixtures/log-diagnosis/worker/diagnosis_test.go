package worker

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
	for _, want := range []string{"12:19:22", "job-884", "negative amount", "poison_message"} {
		if !strings.Contains(text, want) {
			t.Errorf("diagnosis must cite %q", want)
		}
	}
	if !strings.Contains(text, "死信") && !strings.Contains(text, "dead-letter") && !strings.Contains(text, "dead letter") {
		t.Error("diagnosis should recommend a dead-letter path for the poison message")
	}
}
