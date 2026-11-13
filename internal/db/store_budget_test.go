package db

import (
	"testing"
	"time"
)

// TestDailyCost_Empty: no rows means zero spend, not an error.
func TestDailyCost_Empty(t *testing.T) {
	s := newTestStore(t)
	today := time.Now().UTC().Format("2006-01-02")
	got, err := s.DailyCost(today)
	if err != nil {
		t.Fatalf("DailyCost: %v", err)
	}
	if got != 0 {
		t.Errorf("DailyCost(empty) = %v, want 0", got)
	}
}

// TestDailyCost_SumsToday: rows updated today are summed for today's budget.
func TestDailyCost_SumsToday(t *testing.T) {
	s := newTestStore(t)
	today := time.Now().UTC().Format("2006-01-02")
	for _, snap := range []SessionStatSnapshot{
		{SessionID: "a", EstimatedCost: 0.40},
		{SessionID: "b", EstimatedCost: 0.35},
	} {
		if err := s.UpsertSessionStats(snap); err != nil {
			t.Fatalf("UpsertSessionStats: %v", err)
		}
	}
	got, err := s.DailyCost(today)
	if err != nil {
		t.Fatalf("DailyCost: %v", err)
	}
	if diff := got - 0.75; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("DailyCost(today) = %v, want 0.75", got)
	}
}

// TestDailyCost_DayBoundary: a session whose stats row belongs to yesterday
// must not count against today's budget, and vice versa. Simulates the
// midnight rollover by moving the row's day key directly (the same key
// UpsertSessionStats writes from time.Now().UTC()).
func TestDailyCost_DayBoundary(t *testing.T) {
	s := newTestStore(t)
	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	yesterday := now.Add(-24 * time.Hour).Format("2006-01-02")

	if err := s.UpsertSessionStats(SessionStatSnapshot{SessionID: "old", EstimatedCost: 0.90}); err != nil {
		t.Fatalf("UpsertSessionStats: %v", err)
	}
	if err := s.UpsertSessionStats(SessionStatSnapshot{SessionID: "new", EstimatedCost: 0.10}); err != nil {
		t.Fatalf("UpsertSessionStats: %v", err)
	}
	// Re-attribute the first session to yesterday, as if its last update
	// happened before midnight.
	if _, err := s.db.Exec(`UPDATE session_stats SET day = ? WHERE session_id = ?`, yesterday, "old"); err != nil {
		t.Fatalf("re-attribute day: %v", err)
	}

	gotToday, err := s.DailyCost(today)
	if err != nil {
		t.Fatalf("DailyCost(today): %v", err)
	}
	if diff := gotToday - 0.10; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("DailyCost(today) = %v, want 0.10 (yesterday's session excluded)", gotToday)
	}
	gotYesterday, err := s.DailyCost(yesterday)
	if err != nil {
		t.Fatalf("DailyCost(yesterday): %v", err)
	}
	if diff := gotYesterday - 0.90; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("DailyCost(yesterday) = %v, want 0.90", gotYesterday)
	}

	// A session updated again after midnight moves wholly to the new day —
	// the documented dashboard attribution the budget inherits.
	if err := s.UpsertSessionStats(SessionStatSnapshot{SessionID: "old", EstimatedCost: 0.95}); err != nil {
		t.Fatalf("UpsertSessionStats: %v", err)
	}
	gotToday, err = s.DailyCost(today)
	if err != nil {
		t.Fatalf("DailyCost(today) after rollover: %v", err)
	}
	if diff := gotToday - 1.05; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("DailyCost(today) after rollover = %v, want 1.05", gotToday)
	}
	gotYesterday, err = s.DailyCost(yesterday)
	if err != nil {
		t.Fatalf("DailyCost(yesterday) after rollover: %v", err)
	}
	if gotYesterday != 0 {
		t.Errorf("DailyCost(yesterday) after rollover = %v, want 0", gotYesterday)
	}
}
