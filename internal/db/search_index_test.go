package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/types"
)

// planOf returns the flattened EXPLAIN QUERY PLAN for a statement.
func planOf(t *testing.T, q interface {
	Query(string, ...any) (*sql.Rows, error)
}, sqlText string, args ...any) string {
	t.Helper()
	rows, err := q.Query("EXPLAIN QUERY PLAN "+sqlText, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		parts = append(parts, detail)
	}
	return strings.Join(parts, " | ")
}

// The substring search is the one path that can scan every row. It must be
// driven by the timestamp index so `ORDER BY ... LIMIT n` can stop after n
// matches; the alternative plan sorts every match and was ~800x slower on a
// 50k-row table.
func TestShortQuerySearchUsesTimestampIndex(t *testing.T) {
	s := newTestStore(t) // :memory: — schema and plan do not depend on storage
	sqlText, args := likeSearchQuery("客户", SearchOptions{Limit: 20}, 20)

	plan := planOf(t, s.db, sqlText, args...)
	if strings.Contains(plan, "TEMP B-TREE") {
		t.Errorf("substring search sorts every match instead of walking the index: %s", plan)
	}
	if !strings.Contains(plan, "idx_messages_timestamp") {
		t.Errorf("substring search is not using idx_messages_timestamp: %s", plan)
	}
}

// Same requirement for the full-text path: bm25() forced a temp b-tree over
// every match (33k of them for a common term), which is what made a 4-second
// sidebar search.
func TestFullTextSearchDoesNotSortEveryMatch(t *testing.T) {
	s := newTestStore(t)
	if !s.fts {
		t.Skip("FTS5 unavailable")
	}
	sqlText, args := ftsSearchQuery("客户经理", SearchOptions{Limit: 20}, 20)

	plan := planOf(t, s.db, sqlText, args...)
	if strings.Contains(plan, "TEMP B-TREE") {
		t.Errorf("full-text search materialises and sorts every match: %s", plan)
	}
}

// The user's text is a literal. Without escaping, "100%" matched anything
// containing "100" and "a_b" matched "axb" — results the user never asked for,
// and no way to search for those characters.
func TestSearchTreatsWildcardsLiterally(t *testing.T) {
	s := newTestStore(t)
	s.fts = false // force the LIKE path, where wildcards are meaningful
	if err := s.Create(&types.Session{ID: "w1", Title: "wild"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	for i, content := range []string{"进度 100% 完成", "总共有 1000 条记录", "变量 a_b 未定义", "变量 axb 未定义"} {
		if err := s.AppendMessage("w1", types.Message{
			ID: string(rune('a' + i)), Role: types.RoleUser, Content: content,
			Timestamp: time.Now().Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}

	percent, err := s.SearchMessagesFiltered(SearchOptions{Query: "100%", Limit: 10})
	if err != nil {
		t.Fatalf("search 100%%: %v", err)
	}
	if len(percent) != 1 {
		t.Errorf("searching %q returned %d rows, want 1 ('%%' must not be a wildcard)", "100%", len(percent))
	}

	underscore, err := s.SearchMessagesFiltered(SearchOptions{Query: "a_b", Limit: 10})
	if err != nil {
		t.Fatalf("search a_b: %v", err)
	}
	if len(underscore) != 1 {
		t.Errorf("searching %q returned %d rows, want 1 ('_' must not be a wildcard)", "a_b", len(underscore))
	}
	if len(underscore) == 1 && !strings.Contains(underscore[0].Content, "a_b") {
		t.Errorf("searching %q matched %q", "a_b", underscore[0].Content)
	}
}

// A one- or two-character query that matches nothing has no index to lean on:
// it is a full scan. It must give up on a deadline instead of holding the
// search box (and, before the read pool, the whole app) for half a minute.
//
// The deadline is exercised by starving the pool rather than by seeding a table
// big enough to be slow: with the only search connection held, the query cannot
// start, and database/sql honours the context while it waits. A slow query in
// flight is cancelled by the driver's sqlite3_interrupt, same context.
func TestSearchTimesOutInsteadOfRunningForever(t *testing.T) {
	s, err := New(Config{Path: filepath.Join(t.TempDir(), "deadline.db")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()
	if err := s.Create(&types.Session{ID: "t1", Title: "timeout"}); err != nil {
		t.Fatalf("create: %v", err)
	}

	s.readDB.SetMaxOpenConns(1)
	held, err := s.readDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("hold connection: %v", err)
	}
	defer held.Close()

	s.searchTimeout = 50 * time.Millisecond
	start := time.Now()
	_, err = s.SearchMessagesFiltered(SearchOptions{Query: "客户", Limit: 5})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("search returned without error while its pool was exhausted and the deadline had passed")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("search failed with %q, want a timeout message", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("search took %s to give up on a 50ms deadline", elapsed)
	}
}

// Search runs on its own pool for file-backed databases so a slow query cannot
// starve the single connection that writes messages.
func TestSearchPoolIsSeparate(t *testing.T) {
	fileStore, err := New(Config{Path: filepath.Join(t.TempDir(), "pool.db")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer fileStore.Close()
	if fileStore.readDB == nil {
		t.Error("file-backed store has no separate search pool")
	} else if fileStore.readDB == fileStore.db {
		t.Error("search pool is the main pool")
	}

	// For :memory: a second pool would be a second, empty database.
	memStore := newTestStore(t)
	if memStore.readDB != nil {
		t.Error("in-memory store opened a second pool, which would not see its tables")
	}
}

// The point of the separate pool: while a write transaction holds the main
// connection, a search still answers. Otherwise every keystroke in the sidebar
// waits behind whatever the engine is persisting.
func TestSearchDoesNotWaitForTheWriteConnection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.db")
	s, err := New(Config{Path: path})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()
	if err := s.Create(&types.Session{ID: "b1", Title: "busy"}); err != nil {
		t.Fatalf("create: %v", err)
	}

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO messages (id, session_id, role, content, tool_calls,
		tool_id, timestamp, token_count, cache_hit) VALUES ('x1','b1','user','未提交的内容','[]','',?,0,0)`,
		time.Now().Format(time.RFC3339)); err != nil {
		t.Fatalf("insert under tx: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := s.SearchMessagesFiltered(SearchOptions{Query: "未提交", Limit: 5})
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("search failed while a write transaction was open: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("search blocked on the write connection")
	}
}
