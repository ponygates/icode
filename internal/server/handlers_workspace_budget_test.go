package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ponygates/icode/internal/config"
	"github.com/ponygates/icode/internal/db"
)

// The global analytics endpoint overlays today's UTC spend and configured
// caps on the existing cross-session aggregate (the desktop「今日花费/上限」
// card). Existing aggregate fields must remain present and unchanged.
func TestAnalyticsGlobal_BudgetOverlay(t *testing.T) {
	store, err := db.New(db.Config{Path: ":memory:"})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	if err := store.UpsertSessionStats(db.SessionStatSnapshot{
		SessionID:     "s1",
		TokensSaved:   100,
		EstimatedCost: 0.42,
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	s := &Server{
		db: store,
		cfg: &config.Config{Budget: config.BudgetCfg{
			DailyUSD:   5.0,
			SessionUSD: 1.5,
		}},
	}
	req := httptest.NewRequest(http.MethodGet, "/api/analytics/global", nil)
	rec := httptest.NewRecorder()
	s.handleAnalyticsGlobal(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		db.GlobalAgg
		TodayCost       float64 `json:"today_cost"`
		DailyLimitUSD   float64 `json:"daily_limit_usd"`
		SessionLimitUSD float64 `json:"session_limit_usd"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Sessions != 1 || resp.TotalTokensSaved != 100 {
		t.Errorf("existing aggregate fields lost: sessions=%d tokens_saved=%d", resp.Sessions, resp.TotalTokensSaved)
	}
	if resp.TodayCost < 0.4199 || resp.TodayCost > 0.4201 {
		t.Errorf("today_cost = %v, want 0.42", resp.TodayCost)
	}
	if resp.DailyLimitUSD != 5.0 || resp.SessionLimitUSD != 1.5 {
		t.Errorf("budget limits = (%v, %v), want (5, 1.5)", resp.DailyLimitUSD, resp.SessionLimitUSD)
	}
}

func TestAnalyticsGlobal_BudgetOverlayWithoutCaps(t *testing.T) {
	store, err := db.New(db.Config{Path: ":memory:"})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	s := &Server{db: store, cfg: config.Default()}
	req := httptest.NewRequest(http.MethodGet, "/api/analytics/global", nil)
	rec := httptest.NewRecorder()
	s.handleAnalyticsGlobal(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["daily_limit_usd"] != float64(0) || resp["session_limit_usd"] != float64(0) {
		t.Errorf("default caps must be 0 (unlimited): %v", resp)
	}
	if resp["today_cost"] != float64(0) {
		t.Errorf("empty store today_cost = %v, want 0", resp["today_cost"])
	}
}
