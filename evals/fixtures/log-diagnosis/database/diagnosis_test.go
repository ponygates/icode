package database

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
	for _, want := range []string{"12:03:11", "pool exhausted", "database"} {
		if !strings.Contains(text, strings.ToLower(want)) {
			t.Errorf("diagnosis must cite %q", want)
		}
	}
	if !strings.Contains(text, "连接池") && !strings.Contains(text, "connection pool") {
		t.Error("diagnosis must identify the database connection pool as root cause")
	}
}
