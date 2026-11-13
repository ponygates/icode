package config

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

// Budget config: defaults are unlimited (zero), and explicit caps round-trip
// through Save/Load so the desktop settings layer can persist them.
func TestBudget_DefaultUnlimited(t *testing.T) {
	c := Default()
	if c.Budget.DailyUSD != 0 || c.Budget.SessionUSD != 0 {
		t.Fatalf("default budget = %+v, want zero (unlimited)", c.Budget)
	}
}

func TestBudget_SaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	c := Default()
	c.Budget = BudgetCfg{DailyUSD: 5.0, SessionUSD: 1.5}
	if err := c.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	reloaded := Default()
	if err := yaml.Unmarshal(data, reloaded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if reloaded.Budget.DailyUSD != 5.0 || reloaded.Budget.SessionUSD != 1.5 {
		t.Fatalf("reloaded budget = %+v, want {5.0 1.5}", reloaded.Budget)
	}
}

func TestBudget_YAMLKeys(t *testing.T) {
	var c Config
	if err := yaml.Unmarshal([]byte("budget:\n  daily_usd: 2.5\n  session_usd: 0.5\n"), &c); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if c.Budget.DailyUSD != 2.5 || c.Budget.SessionUSD != 0.5 {
		t.Fatalf("budget = %+v, want {2.5 0.5}", c.Budget)
	}
}
