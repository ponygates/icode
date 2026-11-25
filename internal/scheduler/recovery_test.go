package scheduler

import (
	"context"
	"testing"
	"time"
)

type recoveryStore struct {
	tasks     []Task
	saved     map[string]Task
	recovered int
}

func (s *recoveryStore) LoadAutomations() ([]Task, error) { return s.tasks, nil }
func (s *recoveryStore) SaveAutomation(t Task) error {
	if s.saved == nil {
		s.saved = map[string]Task{}
	}
	s.saved[t.ID] = t
	return nil
}
func (s *recoveryStore) DeleteAutomation(string) error                       { return nil }
func (s *recoveryStore) AppendAutomationRun(RunRecord) error                 { return nil }
func (s *recoveryStore) ListAutomationRuns(string, int) ([]RunRecord, error) { return nil, nil }
func (s *recoveryStore) RecoverInterruptedRuns(time.Time) (int, error)       { return s.recovered, nil }

func TestStartRecoversWithoutReplayingMissedRuns(t *testing.T) {
	now := time.Now()
	enabled := true
	disabled := false
	store := &recoveryStore{
		recovered: 2,
		tasks: []Task{
			{ID: "due", Name: "due", Schedule: "every:1h", Enabled: &enabled, NextRun: now.Add(-24 * time.Hour)},
			{ID: "future", Name: "future", Schedule: "every:1h", Enabled: &enabled, NextRun: now.Add(time.Hour)},
			{ID: "disabled", Name: "disabled", Schedule: "every:1h", Enabled: &disabled, NextRun: now.Add(-time.Hour)},
		},
	}
	eng := &fakeEngine{}
	s := New(store, eng, nil)
	s.tickInterval = time.Hour
	s.Start(context.Background())
	s.Stop()

	due, _ := s.Get("due")
	if !due.NextRun.After(now.Add(59 * time.Minute)) {
		t.Fatalf("due task would immediately catch up: next=%v now=%v", due.NextRun, now)
	}
	if saved, ok := store.saved["due"]; !ok || !saved.NextRun.Equal(due.NextRun) {
		t.Fatalf("recovered schedule was not persisted: saved=%+v due=%+v", saved, due)
	}
	future, _ := s.Get("future")
	if !future.NextRun.Equal(now.Add(time.Hour)) {
		t.Fatalf("future schedule changed: %v", future.NextRun)
	}
	if _, ok := store.saved["future"]; ok {
		t.Fatal("future task was unnecessarily persisted")
	}
	disabledTask, _ := s.Get("disabled")
	if !disabledTask.NextRun.Equal(now.Add(-time.Hour)) {
		t.Fatalf("disabled schedule changed: %v", disabledTask.NextRun)
	}
	if n := eng.sendCount(); n != 0 {
		t.Fatalf("recovery replayed %d run(s), want 0", n)
	}
}
