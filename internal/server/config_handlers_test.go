package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/config"
)

// POST /api/config/lang used to only mutate memory and never persist; the
// setting must survive a reload and be written through the config lock.
func TestSetLanguagePersists(t *testing.T) {
	home := isolateHome(t)
	srv, base := newSecurityTestServer(t)

	httpDo(t, http.MethodPost, base+"/api/config/lang", `{"language":"en"}`, http.StatusOK, nil)

	srv.cfg.WithRLock(func() {
		if srv.cfg.Language != "en" {
			t.Fatalf("live language = %q, want en", srv.cfg.Language)
		}
	})
	data, err := os.ReadFile(filepath.Join(home, ".icode", "config.yaml"))
	if err != nil {
		t.Fatalf("read persisted config: %v", err)
	}
	if !strings.Contains(string(data), "language: en") {
		t.Fatalf("language not persisted:\n%s", data)
	}
}

// Reset must restore behaviour defaults while preserving provider credentials
// (encrypted on disk) and custom model entries.
func TestConfigResetKeepsProvidersAndModels(t *testing.T) {
	isolateHome(t)
	srv, base := newSecurityTestServer(t)

	if err := srv.cfg.WithLock(func() error {
		srv.cfg.Providers["deepseek"] = config.ProviderCfg{APIKey: "sk-keep", APIBase: "https://example.com"}
		srv.cfg.Models = []config.ModelCfg{{ID: "m1", Provider: "deepseek", ModelID: "deepseek-chat"}}
		srv.cfg.Defaults.Mode = "yolo"
		srv.cfg.Defaults.Temperature = 1.5
		return nil
	}); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	httpDo(t, http.MethodPost, base+"/api/config/reset", `{}`, http.StatusOK, nil)

	root := config.Default()
	if err := srv.cfg.WithLock(func() error {
		// Read the map directly: Provider() takes the read lock and would
		// deadlock here (the write lock is already held).
		if p, ok := srv.cfg.Providers["deepseek"]; !ok || p.APIKey != "sk-keep" {
			t.Fatalf("provider after reset = %+v ok=%v, want preserved key", p, ok)
		}
		if len(srv.cfg.Models) != 1 {
			t.Fatalf("models after reset = %d, want 1", len(srv.cfg.Models))
		}
		if srv.cfg.Defaults.Mode != root.Defaults.Mode {
			t.Fatalf("mode after reset = %q, want %q", srv.cfg.Defaults.Mode, root.Defaults.Mode)
		}
		if srv.cfg.Defaults.Temperature == 1.5 {
			t.Fatal("temperature not reset")
		}
		return nil
	}); err != nil {
		t.Fatalf("inspect config: %v", err)
	}
}
