package server

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// isolateRegistry redirects TMP/TEMP at a per-test scratch dir (same trick
// as redirectTemp, kept separate for clarity) so registry tests never touch
// the real %TEMP%/icode/registry.
func isolateRegistry(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	return tmp
}

func TestRegistryKeyStable(t *testing.T) {
	a, b := registryKey(`E:\work\project-a`), registryKey(`E:\work\project-a`)
	if a != b {
		t.Errorf("same cwd produced different keys: %s vs %s", a, b)
	}
	if a == registryKey(`E:\work\project-b`) {
		t.Error("different cwds produced the same key")
	}
}

func TestRegistryWriteReadRemove(t *testing.T) {
	isolateRegistry(t)
	e := registryEntry{
		Port:    57356,
		Token:   "tok-123",
		PID:     4242,
		CWD:     `E:\work\project-a`,
		Started: time.Now().Truncate(time.Second),
	}
	if err := writeRegistryEntry(e); err != nil {
		t.Fatalf("write: %v", err)
	}
	// File mode 0600 — the record carries the Bearer token. POSIX modes do
	// not map onto Windows ACLs (every mode reads back as 0666 there, the
	// user-profile TEMP dir carries the real protection), so only Unix can
	// assert the bits.
	if runtime.GOOS != "windows" {
		info, err := os.Stat(registryPath(e.CWD))
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v, want 0600", info.Mode().Perm())
		}
	}
	got, err := readRegistryEntry(e.CWD)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.Port != e.Port || got.Token != e.Token || got.PID != e.PID || got.CWD != e.CWD {
		t.Errorf("roundtrip mismatch: %+v", got)
	}
	if !got.Started.Equal(e.Started) {
		t.Errorf("started = %v, want %v", got.Started, e.Started)
	}

	removeRegistryEntry(e.CWD)
	if _, err := readRegistryEntry(e.CWD); !os.IsNotExist(err) {
		t.Errorf("after remove, read err = %v, want not-exist", err)
	}
	// Removing an absent entry is a no-op, not an error.
	removeRegistryEntry(e.CWD)
}

// A dead entry (nothing listening on the port, past the startup grace) must
// be reaped so the registry self-heals after crashes.
func TestSweepRemovesDeadEntry(t *testing.T) {
	isolateRegistry(t)
	e := registryEntry{
		Port:    1, // nothing listens here
		Token:   "tok",
		CWD:     `E:\work\dead`,
		Started: time.Now().Add(-2 * time.Minute), // past grace
	}
	if err := writeRegistryEntry(e); err != nil {
		t.Fatalf("write: %v", err)
	}
	sweepRegistry(`E:\other`, time.Second)
	if _, err := os.Stat(registryPath(e.CWD)); !os.IsNotExist(err) {
		t.Error("dead entry survived the sweep")
	}
}

// A live backend's entry must survive: the sweep probes /api/health and an
// HTTP 200 keeps the record.
func TestSweepKeepsLiveEntry(t *testing.T) {
	isolateRegistry(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	e := registryEntry{
		Port:    port,
		Token:   "tok",
		CWD:     `E:\work\live`,
		Started: time.Now().Add(-2 * time.Minute), // past grace, must survive anyway
	}
	if err := writeRegistryEntry(e); err != nil {
		t.Fatalf("write: %v", err)
	}
	sweepRegistry(`E:\other`, time.Second)
	if _, err := os.Stat(registryPath(e.CWD)); err != nil {
		t.Errorf("live entry was reaped: %v", err)
	}
}

// A peer that answers /api/health with a non-200 (foreign server squatting
// the port) is stale either way — its record must go.
func TestSweepRemovesNonHealthEntry(t *testing.T) {
	isolateRegistry(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r) // 404 on everything, including /api/health
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	e := registryEntry{
		Port:    port,
		Token:   "tok",
		CWD:     `E:\work\squatter`,
		Started: time.Now().Add(-2 * time.Minute),
	}
	if err := writeRegistryEntry(e); err != nil {
		t.Fatalf("write: %v", err)
	}
	sweepRegistry(`E:\other`, time.Second)
	if _, err := os.Stat(registryPath(e.CWD)); !os.IsNotExist(err) {
		t.Error("non-200 entry survived the sweep")
	}
}

// Young entries are protected: a peer could be mid-startup (record written
// after Listen but before Serve), so the grace window must hold.
func TestSweepGraceProtectsYoungEntry(t *testing.T) {
	isolateRegistry(t)
	e := registryEntry{
		Port:    1, // nothing listens here
		Token:   "tok",
		CWD:     `E:\work\young`,
		Started: time.Now(), // inside grace
	}
	if err := writeRegistryEntry(e); err != nil {
		t.Fatalf("write: %v", err)
	}
	sweepRegistry(`E:\other`, 30*time.Second)
	if _, err := os.Stat(registryPath(e.CWD)); err != nil {
		t.Error("young entry was reaped despite the grace window")
	}
}

// The sweeper's own record is never probed (this instance may not be serving
// yet) — it must survive unconditionally.
func TestSweepSkipsOwnEntry(t *testing.T) {
	isolateRegistry(t)
	own := `E:\work\own`
	e := registryEntry{
		Port:    1, // dead even
		Token:   "tok",
		CWD:     own,
		Started: time.Now().Add(-2 * time.Minute),
	}
	if err := writeRegistryEntry(e); err != nil {
		t.Fatalf("write: %v", err)
	}
	sweepRegistry(own, time.Second)
	if _, err := os.Stat(registryPath(own)); err != nil {
		t.Error("own entry was reaped by its own sweep")
	}
}

// Corrupt records (truncated writes, foreign files) are reaped so the
// registry never accumulates garbage.
func TestSweepReapsCorruptEntry(t *testing.T) {
	isolateRegistry(t)
	if err := os.MkdirAll(registryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(registryDir(), registryKey(`E:\work\corrupt`)+".json")
	if err := os.WriteFile(bad, []byte(`{"port": not-json`), 0o600); err != nil {
		t.Fatal(err)
	}
	sweepRegistry(`E:\other`, time.Second)
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Error("corrupt entry survived the sweep")
	}
}
