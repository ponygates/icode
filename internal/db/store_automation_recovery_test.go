package db

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/scheduler"
)

func TestRecoverInterruptedRuns(t *testing.T) {
	s, err := New(Config{Path: filepath.Join(t.TempDir(), "recovery.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	started := time.Now().UTC().Add(-time.Hour)
	for _, rec := range []scheduler.RunRecord{
		{ID: "stale", TaskID: "auto-1", StartedAt: started, Status: "running"},
		{ID: "active", TaskID: "auto-1", StartedAt: time.Now().UTC(), Status: "running"},
		{ID: "done", TaskID: "auto-1", StartedAt: started, FinishedAt: started.Add(time.Second), Status: "ok"},
		{ID: "failed", TaskID: "auto-1", StartedAt: started, FinishedAt: started.Add(time.Second), Status: "error"},
	} {
		if err := s.AppendAutomationRun(rec); err != nil {
			t.Fatal(err)
		}
	}

	cutoff := time.Now().UTC().Add(-11 * time.Minute)
	n, err := s.RecoverInterruptedRuns(cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("recovered %d runs, want 1", n)
	}
	runs, err := s.ListAutomationRuns("auto-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]string{}
	for _, run := range runs {
		statuses[run.ID] = run.Status
		if run.ID == "stale" {
			if run.FinishedAt.IsZero() || run.Error == "" {
				t.Errorf("stale run was not closed with an explanation: %+v", run)
			}
		}
	}
	if statuses["stale"] != "interrupted" || statuses["active"] != "running" || statuses["done"] != "ok" || statuses["failed"] != "error" {
		t.Fatalf("unexpected statuses: %v", statuses)
	}
	if n, err := s.RecoverInterruptedRuns(cutoff); err != nil || n != 0 {
		t.Fatalf("second recovery = (%d, %v), want (0, nil)", n, err)
	}
}
