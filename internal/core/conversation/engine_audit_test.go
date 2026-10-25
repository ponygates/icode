package conversation

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/audit"
	"github.com/ponygates/icode/internal/types"
)

// The engine's audit hook must fire for both outcomes, and must never write
// into the operator's real ~/.icode/audit while tests run.
func TestExecuteToolRecordsAudit(t *testing.T) {
	dir := t.TempDir()
	audit.SetDir(dir)
	audit.SetEnabled(true)
	t.Cleanup(func() {
		audit.SetEnabled(false)
		audit.SetDir("")
	})

	e := newTestEngine()
	out := make(chan types.StreamEvent, 32)

	// A tool call that will fail: the file does not exist.
	tc := types.ToolCall{
		ID:        "call-1",
		Name:      "read_file",
		Arguments: `{"path":"` + filepath.ToSlash(filepath.Join(t.TempDir(), "missing.txt")) + `"}`,
	}
	res := e.executeTool(context.Background(), "sess-audit", tc, out)
	if res == nil {
		t.Fatal("executeTool returned nil")
	}

	path := filepath.Join(dir, time.Now().Format("2006-01-02")+".jsonl")
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("no audit log written: %v", err)
	}
	defer f.Close()

	var events []audit.Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var ev audit.Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("bad jsonl: %v", err)
		}
		events = append(events, ev)
	}
	if len(events) != 1 {
		t.Fatalf("got %d audit events, want exactly 1 per tool call", len(events))
	}
	if events[0].Tool != "read_file" {
		t.Fatalf("wrong tool recorded: %+v", events[0])
	}
	if events[0].Session != "sess-audit" {
		t.Fatalf("session not recorded: %+v", events[0])
	}
	if events[0].Success {
		t.Fatalf("failed call recorded as success: %+v", events[0])
	}
	if events[0].Error == "" {
		t.Fatalf("failure reason not recorded: %+v", events[0])
	}
}

// With the switch off (the default outside the app), nothing is written.
func TestExecuteToolAuditRespectsSwitch(t *testing.T) {
	dir := t.TempDir()
	audit.SetDir(dir)
	audit.SetEnabled(false)
	t.Cleanup(func() { audit.SetDir("") })

	e := newTestEngine()
	out := make(chan types.StreamEvent, 8)
	tc := types.ToolCall{ID: "c", Name: "read_file", Arguments: `{"path":"` + filepath.ToSlash(filepath.Join(t.TempDir(), "x")) + `"}`}
	e.executeTool(context.Background(), "s", tc, out)

	path := filepath.Join(dir, time.Now().Format("2006-01-02")+".jsonl")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("audit written while disabled: %v", err)
	}
}
