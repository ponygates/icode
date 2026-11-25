package logging

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseLevel(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    string
		enabled bool
	}{
		{"", "INFO", true},
		{"debug", "DEBUG", true},
		{"INFO", "INFO", true},
		{"warn", "WARN", true},
		{"error", "ERROR", true},
		{"off", "INFO", false},
		{"disabled", "INFO", false},
	} {
		got, enabled := ParseLevel(tc.in)
		if got.String() != tc.want || enabled != tc.enabled {
			t.Errorf("ParseLevel(%q) = (%s, %v), want (%s, %v)", tc.in, got, enabled, tc.want, tc.enabled)
		}
	}
}

func TestOpenOffCreatesNoFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "icode.log")
	l, err := Open(Options{Path: path, Level: "off"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if l != nil {
		t.Fatal("off must return nil logger")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("off mode created a log file: %v", err)
	}
}

func TestOpenWritesLocalJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "icode.log")
	l, err := Open(Options{Path: path, Level: "info", MaxSizeMB: 1, MaxBackups: 2})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer l.Close()
	if l.Path() != path {
		t.Errorf("Path = %q, want %q", l.Path(), path)
	}
	l.Info("turn_end", "session_id", "s1", "duration_ms", 42)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(data), &rec); err != nil {
		t.Fatalf("log is not JSON: %v\n%s", err, data)
	}
	if rec["msg"] != "turn_end" || rec["level"] != "INFO" || rec["session_id"] != "s1" || rec["duration_ms"] != float64(42) {
		t.Errorf("unexpected record: %v", rec)
	}
	if rec["source"] == nil {
		t.Error("source missing (needed to locate the emitting code)")
	}
}

func TestRotatingWriter_RotatesAndKeepsBackups(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "icode.log")
	w, err := OpenRotatingWriter(path, 100, 2)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer w.Close()
	if _, err := w.Write([]byte(strings.Repeat("a", 60) + "\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(strings.Repeat("b", 60) + "\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(strings.Repeat("c", 60) + "\n")); err != nil {
		t.Fatal(err)
	}
	active, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(active, []byte("ccc")) || bytes.Contains(active, []byte("aaa")) {
		t.Errorf("active file should contain newest write only: %q", active)
	}
	one, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(one, []byte("bbb")) {
		t.Errorf(".1 should contain previous write: %q", one)
	}
	two, err := os.ReadFile(path + ".2")
	if err != nil {
		t.Fatalf(".2 should retain the oldest kept backup: %v", err)
	}
	if !bytes.Contains(two, []byte("aaa")) {
		t.Errorf(".2 should contain the oldest write: %q", two)
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Errorf("oldest backup beyond maxBackups should be dropped: %v", err)
	}
}

func TestRotatingWriter_WriteAfterClose(t *testing.T) {
	w, err := OpenRotatingWriter(filepath.Join(t.TempDir(), "icode.log"), 1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("second Close should be idempotent: %v", err)
	}
	if _, err := w.Write([]byte("x")); err == nil {
		t.Fatal("write after close must fail")
	}
}
