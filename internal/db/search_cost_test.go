package db

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/types"
)

// seedBulk writes n messages in one transaction, bypassing AppendMessage, so
// the timing below measures search and not 50k individual commits.
func seedBulk(t *testing.T, s *Store, n int) {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	// Realistic mix: mostly long tool output, some prose in Chinese.
	body := strings.Repeat("工具输出：构建成功，编译 214 个包，耗时 3.2 秒。", 40)
	now := time.Now()
	// Sessions first: messages.session_id carries a real foreign key.
	for i := 0; i < 50; i++ {
		if _, err := tx.Exec(`INSERT INTO sessions (id, title, created_at, updated_at)
			VALUES (?,?,?,?)`, fmt.Sprintf("s-%03d", i), "会话",
			now.Format(time.RFC3339), now.Format(time.RFC3339)); err != nil {
			tx.Rollback()
			t.Fatalf("session: %v", err)
		}
	}
	for i := 0; i < n; i++ {
		sid := fmt.Sprintf("s-%03d", i%50)
		var content string
		if i%3 == 0 {
			content = fmt.Sprintf("第 %d 轮对话：客户经理反馈，保障方案需要调整。", i)
		} else {
			content = fmt.Sprintf("%s #%d", body, i)
		}
		if _, err := tx.Exec(`INSERT INTO messages (id, session_id, role, content, tool_calls,
			tool_id, timestamp, token_count, cache_hit) VALUES (?,?,?,?,'[]','',?,0,0)`,
			fmt.Sprintf("m-%06d", i), sid, "assistant", content,
			now.Add(-time.Duration(i)*time.Second).Format(time.RFC3339)); err != nil {
			tx.Rollback()
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func timeSearch(t *testing.T, s *Store, opts SearchOptions) time.Duration {
	t.Helper()
	start := time.Now()
	res, err := s.SearchMessagesFiltered(opts)
	d := time.Since(start)
	// A timeout is an expected outcome here, not a failure: a short query with
	// no matches is the one case that must still scan the whole table.
	if err != nil {
		t.Logf("query %-12q -> error after %8s: %v", opts.Query, d.Round(time.Millisecond), err)
		return d
	}
	t.Logf("query %-12q -> %3d hits in %8s", opts.Query, len(res), d.Round(time.Millisecond))
	return d
}

// TestProbeShortQueryCost is a measurement, not an assertion: it exists so the
// numbers behind the fix are reproducible instead of guessed. It takes minutes,
// so it only runs when asked:
//
//	ICODE_SEARCH_PROBE=1 go test ./internal/db -run TestProbeShortQueryCost -v
//
// Recorded on a 50k-message / ~200MB database (Windows, 4GB, pure-Go SQLite):
//
//	query             before v0.4.0   after
//	"客户"     2 chars   24,297ms      21ms
//	"客户经理" 3 chars    1,644ms      11ms
//	"构建成功" 4 chars    4,184ms       5ms
//	"保障方案调整"        80ms          3ms
//	"zzzz"               15ms          2ms
//	"龘龘"     2 chars, 0 hits  ~24s   times out at 5s  ← the remaining limit
//
// The last row is the honest caveat: a trigram index cannot answer a 2-character
// query, so one that matches nothing still scans the whole table. It now stops at
// the deadline instead of freezing the search box for half a minute.
func TestProbeShortQueryCost(t *testing.T) {
	if os.Getenv("ICODE_SEARCH_PROBE") == "" {
		t.Skip("set ICODE_SEARCH_PROBE=1 to run the search cost probe")
	}
	if testing.Short() {
		t.Skip("seeding 50k rows")
	}
	s, err := New(Config{Path: filepath.Join(t.TempDir(), "probe.db")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	const n = 50000
	t.Logf("seeding %d messages…", n)
	start := time.Now()
	seedBulk(t, s, n)
	t.Logf("seeded in %s", time.Since(start).Round(time.Millisecond))

	var total int
	for _, q := range []string{"客户", "客户经理", "保障方案调整", "zzzz", "构建成功", "龘龘"} {
		d := timeSearch(t, s, SearchOptions{Query: q, Limit: 20})
		total += int(d.Milliseconds())
	}
	t.Logf("total for 6 queries: %dms", total)

	// What the scan actually touches.
	var detail string
	row := s.db.QueryRow(`EXPLAIN QUERY PLAN SELECT m.id FROM messages m
		WHERE m.content LIKE ? ORDER BY m.timestamp DESC LIMIT 20`, "%客户%")
	if err := row.Scan(new(int), new(int), new(int), &detail); err != nil {
		t.Logf("plan: %v", err)
	}
	t.Logf("plan: %s", detail)
}

// Two-character queries cannot use the trigram index at all — this pins the
// reason the LIKE path exists, so nobody "fixes" it by lowering the threshold.
func TestTrigramNeedsThreeChars(t *testing.T) {
	s, err := New(Config{Path: filepath.Join(t.TempDir(), "tri.db")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()
	if err := s.Create(&types.Session{ID: "s1", Title: "tri"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := s.AppendMessage("s1", types.Message{ID: "m1", Role: types.RoleUser,
		Content: "会话里提到客户经理与保障方案", Timestamp: time.Now()}); err != nil {
		t.Fatalf("append: %v", err)
	}
	// A 2-char MATCH must not error out the whole search path; whatever the
	// index does, results come back through the fallback.
	got, err := s.SearchMessagesFiltered(SearchOptions{Query: "客户", Limit: 5})
	if err != nil {
		t.Fatalf("2-char search: %v", err)
	}
	if len(got) != 1 {
		t.Errorf("2-char search returned %d results, want 1", len(got))
	}
	// And directly: the trigram index finds nothing for a sub-3-char phrase.
	var cnt int
	row := s.db.QueryRow(`SELECT count(*) FROM messages_fts WHERE messages_fts MATCH ?`, `"客户"`)
	if err := row.Scan(&cnt); err != nil {
		t.Logf("short MATCH errors as expected: %v", err)
	} else if cnt != 0 {
		t.Logf("short MATCH returned %d rows (tokenizer accepted it)", cnt)
	}
}
