package audit

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every test redirects the output directory: writing into the operator's real
// ~/.icode/audit from a test run is the same class of bug as a test writing
// into their real sandbox grants.
func withTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	SetDir(dir)
	SetEnabled(true)
	t.Cleanup(func() {
		SetEnabled(false)
		SetDir("")
	})
	return dir
}

func readEvents(t *testing.T, dir string) []Event {
	t.Helper()
	path := filepath.Join(dir, time.Now().Format("2006-01-02")+".jsonl")
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open log: %v", err)
	}
	defer f.Close()

	var out []Event
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("invalid jsonl line %q: %v", sc.Text(), err)
		}
		out = append(out, ev)
	}
	return out
}

func TestRecordWritesOneJSONLinePerEvent(t *testing.T) {
	dir := withTempDir(t)

	Record(Event{Tool: "read_file", Decision: DecisionAllow, Success: true, Path: "/tmp/a.go"})
	Record(Event{Tool: "bash", Decision: DecisionDeny, Denied: true, Success: false, Error: "blocked"})

	events := readEvents(t, dir)
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2", len(events))
	}
	if events[0].Tool != "read_file" || !events[0].Success {
		t.Fatalf("first event wrong: %+v", events[0])
	}
	if events[1].Decision != DecisionDeny || !events[1].Denied {
		t.Fatalf("second event wrong: %+v", events[1])
	}
	if events[0].Time == "" {
		t.Fatal("timestamp not filled in")
	}
}

func TestDisabledWritesNothing(t *testing.T) {
	dir := withTempDir(t)
	SetEnabled(false)

	Record(Event{Tool: "bash", Success: true})

	path := filepath.Join(dir, time.Now().Format("2006-01-02")+".jsonl")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("log written while disabled: %v", err)
	}
}

// The log must not become a second copy of the user's code.
func TestRecordTrimsLongFields(t *testing.T) {
	dir := withTempDir(t)

	Record(Event{
		Tool:  "bash",
		Error: strings.Repeat("x", 1000),
	})

	events := readEvents(t, dir)
	if len(events[0].Error) > 300 {
		t.Fatalf("error field not trimmed: %d chars", len(events[0].Error))
	}
	if !strings.HasSuffix(events[0].Error, "…") {
		t.Fatalf("trimmed field should be marked: %q", events[0].Error)
	}
}

func TestRedactRemovesCredentialPrefixes(t *testing.T) {
	cases := []string{
		"curl -H 'Authorization: Bearer abc123' https://x",
		"token=sk-live-1234567890",
		"git clone https://ghp_deadbeef@github.com/a/b",
		"AKIAIOSFODNN7EXAMPLE",
	}
	for _, in := range cases {
		got := Redact(in)
		if strings.Contains(got, "abc123") || strings.Contains(got, "1234567890") ||
			strings.Contains(got, "deadbeef") || strings.Contains(got, "AKIAIOSFODNN7EXAMPLE") {
			t.Errorf("Redact(%q) leaked: %q", in, got)
		}
	}
}

func TestRedactKeepsCleanStrings(t *testing.T) {
	in := "/home/user/project/main.go"
	if got := Redact(in); got != in {
		t.Fatalf("Redact changed a clean path: %q", got)
	}
}

func TestDirDefaultsUnderHome(t *testing.T) {
	SetDir("")
	t.Cleanup(func() { SetDir("") })

	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	want := filepath.Join(home, ".icode", "audit")
	if got := Dir(); got != want {
		t.Fatalf("Dir() = %q, want %q", got, want)
	}
}
