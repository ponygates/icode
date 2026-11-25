package db

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestMoneySpend_AdditiveSharedLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.db")
	open := func() *Store {
		s, err := New(Config{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	a, b := open(), open()
	day := time.Now().UTC().Format("2006-01-02")
	if err := a.AddMoneySpend("s1", 0.4, day); err != nil {
		t.Fatal(err)
	}
	if err := b.AddMoneySpend("s2", 0.6, day); err != nil {
		t.Fatal(err)
	}
	// A fresh store sees both processes' spend without any analytics request.
	fresh := open()
	for _, tc := range []struct {
		session                string
		wantSession, wantDaily float64
	}{
		{"s1", 0.4, 1.0},
		{"s2", 0.6, 1.0},
	} {
		gotSession, gotDaily, err := fresh.MoneySpend(tc.session, day)
		if err != nil {
			t.Fatal(err)
		}
		if diff := gotSession - tc.wantSession; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("session spend = %v, want %v", gotSession, tc.wantSession)
		}
		if diff := gotDaily - tc.wantDaily; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("daily spend = %v, want %v", gotDaily, tc.wantDaily)
		}
	}

	// Legacy session-lifetime stats remain a floor, but must not replace the
	// additive daily ledger once that day has authoritative ledger entries.
	if err := a.UpsertSessionStats(SessionStatSnapshot{SessionID: "s1", EstimatedCost: 0.9}); err != nil {
		t.Fatal(err)
	}
	if got, daily, err := fresh.MoneySpend("s1", day); err != nil || got < 0.9 || daily != 1.0 {
		t.Fatalf("legacy session floor / daily ledger mismatch: session=%v daily=%v err=%v", got, daily, err)
	}
}

func TestMoneySpend_DailyLedgerDoesNotInheritLifetimeSessionCost(t *testing.T) {
	s := newTestStore(t)
	now := time.Now().UTC()
	yesterday := now.Add(-24 * time.Hour).Format("2006-01-02")
	today := now.Format("2006-01-02")
	if err := s.AddMoneySpend("continued", 10, yesterday); err != nil {
		t.Fatal(err)
	}
	// A session continued after midnight has lifetime stats of 10.1. Only 0.1
	// was spent today; the old 10.0 must not block today's daily budget.
	if err := s.UpsertSessionStats(SessionStatSnapshot{SessionID: "continued", EstimatedCost: 10.1}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMoneySpend("continued", 0.1, today); err != nil {
		t.Fatal(err)
	}
	session, daily, err := s.MoneySpend("continued", today)
	if err != nil {
		t.Fatal(err)
	}
	if session < 10.1 || daily != 0.1 {
		t.Fatalf("session=%v daily=%v, want lifetime >=10.1 and daily 0.1", session, daily)
	}
}

func TestMoneySpend_LegacyDailySnapshotWithoutLedger(t *testing.T) {
	s := newTestStore(t)
	today := time.Now().UTC().Format("2006-01-02")
	if err := s.UpsertSessionStats(SessionStatSnapshot{SessionID: "legacy", EstimatedCost: 0.9}); err != nil {
		t.Fatal(err)
	}
	_, daily, err := s.MoneySpend("", today)
	if err != nil || daily != 0.9 {
		t.Fatalf("legacy daily = %v, err=%v; want 0.9", daily, err)
	}
}

func TestMoneySpend_ConcurrentProcessesDoNotLoseUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget-race.db")
	a, err := New(Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := New(Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	day := time.Now().UTC().Format("2006-01-02")
	var wg sync.WaitGroup
	errCh := make(chan error, 100)
	for i := 0; i < 100; i++ {
		s := a
		if i%2 == 1 {
			s = b
		}
		wg.Add(1)
		go func(store *Store, session string) {
			defer wg.Done()
			if err := store.AddMoneySpend(session, 0.01, day); err != nil {
				errCh <- err
			}
		}(s, []string{"s1", "s2"}[i%2])
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent AddMoneySpend: %v", err)
	}
	s1, daily, err := a.MoneySpend("s1", day)
	if err != nil {
		t.Fatal(err)
	}
	if diff := s1 - 0.5; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("s1 spend = %v, want 0.5", s1)
	}
	if diff := daily - 1.0; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("daily spend = %v, want 1.0", daily)
	}
}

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
