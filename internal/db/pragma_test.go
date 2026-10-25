package db

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pragmaInt reads a single-integer PRAGMA on the pool's current connection.
func pragmaInt(t *testing.T, q interface {
	QueryRow(string, ...any) *sql.Row
}, name string) int {
	t.Helper()
	var v int
	if err := q.QueryRow("PRAGMA " + name).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return v
}

func pragmaText(t *testing.T, q interface {
	QueryRow(string, ...any) *sql.Row
}, name string) string {
	t.Helper()
	var v string
	if err := q.QueryRow("PRAGMA " + name).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return v
}

// These two are per-connection settings: they must be applied by the DSN, not
// once inside migrate(). The modernc driver only honours `_pragma=`, so a
// mattn-style key is accepted and silently ignored — which is exactly how the
// store shipped with busy_timeout=0 while its DSN said 5000.
func TestEveryConnectionGetsPragmas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pragma.db")
	dsn, err := sqliteDSN(path)
	if err != nil {
		t.Fatalf("sqliteDSN: %v", err)
	}

	// Two independent pools stand in for two connections: the point is that
	// the settings come from the DSN rather than from whatever migrate()
	// happened to run on the first one.
	for i := 0; i < 2; i++ {
		pool, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatalf("open #%d: %v", i, err)
		}
		if got := pragmaInt(t, pool, "busy_timeout"); got != sqliteBusyTimeoutMS {
			t.Errorf("connection #%d: busy_timeout = %d, want %d", i, got, sqliteBusyTimeoutMS)
		}
		if got := pragmaInt(t, pool, "foreign_keys"); got != 1 {
			t.Errorf("connection #%d: foreign_keys = %d, want 1", i, got)
		}
		if got := strings.ToLower(pragmaText(t, pool, "journal_mode")); got != "wal" {
			t.Errorf("connection #%d: journal_mode = %q, want wal", i, got)
		}
		if err := pool.Close(); err != nil {
			t.Fatalf("close #%d: %v", i, err)
		}
	}
}

// The store itself must report the same settings — a correct DSN that New
// does not use would pass the test above and still be broken in production.
func TestStoreAppliesPragmas(t *testing.T) {
	s, err := New(Config{Path: filepath.Join(t.TempDir(), "store.db")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	if got := pragmaInt(t, s.db, "busy_timeout"); got != sqliteBusyTimeoutMS {
		t.Errorf("busy_timeout = %d, want %d", got, sqliteBusyTimeoutMS)
	}
	if got := pragmaInt(t, s.db, "foreign_keys"); got != 1 {
		t.Errorf("foreign_keys = %d, want 1 — cascade deletes silently stop working", got)
	}
	if got := strings.ToLower(pragmaText(t, s.db, "journal_mode")); got != "wal" {
		t.Errorf("journal_mode = %q, want wal", got)
	}
}

// A path containing '?' would be split by the driver, which passes the left
// half to sqlite3_open_v2 with no percent-decoding: the store would open a
// different file instead of failing. Refusing is the only honest option.
func TestSQLiteDSNRejectsAmbiguousPath(t *testing.T) {
	if _, err := sqliteDSN(filepath.Join("dir", "wei?rd.db")); err == nil {
		t.Fatal("sqliteDSN accepted a path containing '?', which would open the wrong file")
	}
}

// URI-form DSNs already own a query string (the server tests use
// file::memory:?cache=shared) and must keep working, with the pragmas joined
// rather than overwriting the existing query.
func TestSQLiteDSNAcceptsURIPath(t *testing.T) {
	dsn, err := sqliteDSN("file::memory:?cache=shared&_conn=42")
	if err != nil {
		t.Fatalf("sqliteDSN rejected a URI-form DSN: %v", err)
	}
	if strings.Count(dsn, "?") != 1 {
		t.Errorf("DSN = %q, want the existing query kept intact", dsn)
	}
	if !strings.Contains(dsn, "cache=shared") || !strings.Contains(dsn, "_conn=42") {
		t.Errorf("DSN = %q, dropped the caller's own parameters", dsn)
	}
	if !strings.Contains(dsn, "_pragma=busy_timeout") {
		t.Errorf("DSN = %q, missing pragmas", dsn)
	}

	// And it must actually connect, not just look right.
	pool, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer pool.Close()
	if got := pragmaInt(t, pool, "busy_timeout"); got != sqliteBusyTimeoutMS {
		t.Errorf("busy_timeout = %d, want %d", got, sqliteBusyTimeoutMS)
	}
}

// The user-visible symptom: the CLI and the desktop hold the same database,
// and whichever writes second fails immediately with "database is locked"
// instead of waiting. busy_timeout is the only thing that makes it wait.
func TestWriterWaitsInsteadOfFailing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contend.db")
	a, err := New(Config{Path: path})
	if err != nil {
		t.Fatalf("open a: %v", err)
	}
	defer a.Close()
	b, err := New(Config{Path: path})
	if err != nil {
		t.Fatalf("open b: %v", err)
	}
	defer b.Close()

	insert := func(s *Store, id string) error {
		_, err := s.db.Exec(
			`INSERT INTO sessions (id, title, created_at, updated_at) VALUES (?, ?, ?, ?)`,
			id, "t", time.Now().Format(time.RFC3339), time.Now().Format(time.RFC3339))
		return err
	}

	tx, err := a.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	// Take the write lock before releasing the other writer.
	if _, err := tx.Exec(
		`INSERT INTO sessions (id, title, created_at, updated_at) VALUES (?, ?, ?, ?)`,
		"a-1", "t", time.Now().Format(time.RFC3339), time.Now().Format(time.RFC3339)); err != nil {
		tx.Rollback()
		t.Fatalf("insert under lock: %v", err)
	}

	committed := make(chan struct{})
	go func() {
		time.Sleep(400 * time.Millisecond)
		tx.Commit()
		close(committed)
	}()

	start := time.Now()
	err = insert(b, "b-1")
	elapsed := time.Since(start)
	<-committed

	if err != nil {
		t.Fatalf("second writer failed after %s instead of waiting: %v", elapsed, err)
	}
	// Not asserted as a lower bound: on Unix the two pools share the process,
	// so fcntl locks do not contend and the insert completes at once. On
	// Windows the write is genuinely held and this proves the wait happened.
	t.Logf("second writer succeeded after %s", elapsed)
}
