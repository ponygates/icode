// Package db provides SQLite-backed persistent storage for sessions, messages, and config.
// Uses a pure-Go SQLite driver (modernc.org/sqlite) to avoid CGO dependencies.
package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/ponygates/icode/internal/scheduler"
	"github.com/ponygates/icode/internal/types"
)

// Store implements types.SessionStore with SQLite persistence.
type Store struct {
	db *sql.DB
	// readDB is a second pool used only by search. Searching is the one
	// operation that can scan the whole messages table, and the main pool is
	// capped at one connection so a read cursor can never deadlock against a
	// write (see List). Without a separate pool a slow search holds that single
	// connection and every other database call — including the one persisting
	// the message the user just sent — waits behind it.
	//
	// nil for in-memory databases: a second pool would open a *different*
	// database, since ":memory:" is per-connection.
	readDB *sql.DB
	// fts reports whether the FTS5 index is available. When it is not (build
	// without FTS5), search falls back to LIKE rather than failing.
	fts bool
	// searchTimeout bounds one search. It is a field so tests can force the
	// timeout path without seeding a table large enough to be slow.
	searchTimeout time.Duration
}

// searchTimeoutDefault is how long a single search may run. The worst case is
// a one- or two-character query that matches nothing: a trigram index cannot
// answer it (a 3-character token has no 2-character prefix), so it is a full
// table scan. Returning "timed out" after this long is better than freezing the
// search box for the half minute the scan needs.
const searchTimeoutDefault = 5 * time.Second

// Config configures the database connection.
type Config struct {
	// Path to the SQLite database file. If empty, uses ~/.icode/icode.db
	Path string
}

// sqliteBusyTimeoutMS is how long a write waits for another process's lock
// before giving up. The CLI and the desktop app open the same file, so this
// is the difference between "waits" and "database is locked".
const sqliteBusyTimeoutMS = 5000

// sqliteDSN builds the connection string for the modernc driver.
//
// Every pragma here is per-connection, which is the whole reason they belong
// in the DSN: a PRAGMA executed once during migrate() only configures the
// connection that ran it, and database/sql is free to replace that connection.
//
// The driver only understands `_pragma=` (modernc.org/sqlite's
// applyQueryParams); the mattn-style `_busy_timeout=` / `_journal_mode=` keys
// this store used before were accepted and silently ignored, so
// busy_timeout was 0 and foreign_keys depended on a single Exec surviving.
func sqliteDSN(path string) (string, error) {
	pragmas := fmt.Sprintf("_pragma=busy_timeout(%d)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)",
		sqliteBusyTimeoutMS)
	if strings.HasPrefix(path, "file:") {
		// URI-form DSNs carry their own query string (tests use
		// file::memory:?cache=shared). The driver parses our pragmas out of the
		// query either way and hands the rest to SQLite, which ignores the
		// unknown _pragma key.
		if strings.ContainsRune(path, '?') {
			return path + "&" + pragmas, nil
		}
		return path + "?" + pragmas, nil
	}
	// Without a "file:" prefix the driver splits the name at the first '?' and
	// hands the left part to sqlite3_open_v2 verbatim — no percent-decoding.
	// A '?' in the path would therefore open a truncated, different file
	// rather than fail, so refuse it instead of losing writes to the wrong DB.
	if strings.ContainsRune(path, '?') {
		return "", fmt.Errorf("sqlite path must not contain '?': %q", path)
	}
	return path + "?" + pragmas, nil
}

// parseStoredTime parses an RFC3339 timestamp read from a stored row. An empty
// string is a legitimate "unset" marker (zero time, no log); a malformed
// non-empty value is a data-integrity signal, so it is logged instead of
// silently swallowed.
func parseStoredTime(field, raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		log.Printf("warning: failed to parse %s %q: %v", field, raw, err)
	}
	return t
}

// warnDecode logs a tolerated JSON-decode error on a stored blob instead of
// dropping it. Pass the json.Unmarshal error directly.
func warnDecode(what string, err error) {
	if err != nil {
		log.Printf("warning: failed to decode %s: %v", what, err)
	}
}

// New creates a new SQLite-backed store.
func New(cfg Config) (*Store, error) {
	if cfg.Path == "" {
		home, _ := os.UserHomeDir()
		dir := filepath.Join(home, ".icode")
		if err := os.MkdirAll(dir, 0755); err != nil {
			log.Printf("warning: failed to create data dir %s: %v", dir, err)
		}
		cfg.Path = filepath.Join(dir, "icode.db")
	}

	dsn, err := sqliteDSN(cfg.Path)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	store := &Store{db: db, searchTimeout: searchTimeoutDefault}
	if err := store.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	store.openReadPool(cfg.Path, dsn)

	// For in-memory test mode, use file::memory:?cache=shared
	return store, nil
}

// openReadPool adds the search-only pool. A failure is not fatal: search then
// runs on the main connection and is merely slower to fail under contention,
// which is exactly how the store behaved before this pool existed.
func (s *Store) openReadPool(path, dsn string) {
	if isMemoryDSN(path) {
		return // a second pool would be a second, empty database
	}
	readDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		log.Printf("warning: search pool unavailable, search will share the main connection: %v", err)
		return
	}
	// sql.Open is lazy, so a broken pool would only surface as a failing
	// search. Ping now: if the second connection cannot be established, search
	// falls back to the main pool instead of breaking.
	if err := readDB.Ping(); err != nil {
		log.Printf("warning: search pool unusable, search will share the main connection: %v", err)
		_ = readDB.Close()
		return
	}
	// Two connections: one search in flight, one queued behind it, so a burst
	// of sidebar keystrokes does not serialise into a queue of cancellations.
	readDB.SetMaxOpenConns(2)
	readDB.SetMaxIdleConns(2)
	s.readDB = readDB
}

// isMemoryDSN reports whether path names a database that exists only inside one
// connection, where a second pool would not see the first one's tables.
func isMemoryDSN(path string) bool {
	return path == ":memory:" || strings.HasPrefix(path, "file::memory:") ||
		strings.Contains(path, "mode=memory")
}

// searchHandle is the pool search runs on.
func (s *Store) searchHandle() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

// Close shuts down the database connections.
func (s *Store) Close() error {
	if s.readDB != nil {
		_ = s.readDB.Close()
	}
	return s.db.Close()
}

// ============================================================================
// Migration
// ============================================================================

func (s *Store) migrate() error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			model_id TEXT NOT NULL DEFAULT '',
			provider_name TEXT NOT NULL DEFAULT '',
			metadata TEXT NOT NULL DEFAULT '{}',
			total_input_tokens INTEGER NOT NULL DEFAULT 0,
			total_output_tokens INTEGER NOT NULL DEFAULT 0,
			total_cache_hits INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS messages (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			role TEXT NOT NULL,
			content TEXT NOT NULL DEFAULT '',
			tool_calls TEXT NOT NULL DEFAULT '[]',
			tool_id TEXT NOT NULL DEFAULT '',
			timestamp TEXT NOT NULL,
			token_count INTEGER NOT NULL DEFAULT 0,
			cache_hit INTEGER NOT NULL DEFAULT 0,
			model TEXT NOT NULL DEFAULT '',
			finish_reason TEXT NOT NULL DEFAULT '',
			attachments TEXT NOT NULL DEFAULT '[]',
			thinking TEXT NOT NULL DEFAULT '',
			thinking_signature TEXT NOT NULL DEFAULT '',
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id, timestamp)`,
		// idx_messages_timestamp is created by initSearchIndex, not here — see
		// the comment there for why a failure must not block startup.
		`CREATE TABLE IF NOT EXISTS config (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS model_cache (
			provider TEXT NOT NULL,
			model_id TEXT NOT NULL,
			model_data TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (provider, model_id)
		)`,
		`CREATE TABLE IF NOT EXISTS session_stats (
			session_id TEXT PRIMARY KEY,
			tokens_saved INTEGER NOT NULL DEFAULT 0,
			cache_hit_tokens INTEGER NOT NULL DEFAULT 0,
			estimated_cost REAL NOT NULL DEFAULT 0,
			estimated_saved_cost REAL NOT NULL DEFAULT 0,
			cache_hit_rate REAL NOT NULL DEFAULT 0,
			day TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_session_stats_day ON session_stats(day)`,
		// Authoritative additive budget ledger. Independent of session_stats:
		// analytics snapshots can reset on resume, while budget spend must only
		// ever increase and be visible to every process sharing this database.
		`CREATE TABLE IF NOT EXISTS money_budget (
			scope TEXT PRIMARY KEY,
			amount REAL NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS workspaces (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL DEFAULT '',
			path TEXT NOT NULL DEFAULT '',
			session_ids TEXT NOT NULL DEFAULT '[]',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS automations (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL DEFAULT '',
			prompt TEXT NOT NULL DEFAULT '',
			schedule TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			last_run TEXT NOT NULL DEFAULT '',
			next_run TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS automation_runs (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL,
			started_at TEXT NOT NULL,
			finished_at TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT '',
			output TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			tokens INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS agent_messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			from_session TEXT NOT NULL,
			to_session TEXT NOT NULL,
			body TEXT NOT NULL,
			created_at TEXT NOT NULL,
			read_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_agent_messages_to ON agent_messages(to_session, read_at)`,
		`CREATE INDEX IF NOT EXISTS idx_automation_runs_task ON automation_runs(task_id, started_at)`,
		// Connection settings (foreign_keys, journal_mode, busy_timeout) are
		// applied by sqliteDSN on every connection and deliberately not here.
		// Executing them once in migrate() only configures the one connection
		// that happens to run this loop.
	}

	for i, m := range migrations {
		if _, err := s.db.Exec(m); err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
	}
	// CREATE IF NOT EXISTS never adds columns to an existing database. Probe
	// first instead of issuing ALTER unconditionally: SQLite otherwise reports
	// "duplicate column" on every normal startup, obscuring real migration errors.
	additive := []struct {
		table, column, definition string
	}{
		{"messages", "attachments", "TEXT NOT NULL DEFAULT '[]'"},
		{"messages", "thinking", "TEXT NOT NULL DEFAULT ''"},
		{"messages", "thinking_signature", "TEXT NOT NULL DEFAULT ''"},
		{"automation_runs", "tokens", "INTEGER NOT NULL DEFAULT 0"},
	}
	// Serialize the probe + ALTER sequence across processes. Two apps opening an
	// old database at the same time could otherwise both observe a missing
	// column, after which one ALTER succeeds and the other fails startup.
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	defer func() { _, _ = conn.ExecContext(ctx, `ROLLBACK`) }()
	for _, m := range additive {
		has, err := hasColumn(conn, m.table, m.column)
		if err != nil {
			return fmt.Errorf("inspect column %s.%s: %w", m.table, m.column, err)
		}
		if has {
			continue
		}
		if _, err := conn.ExecContext(ctx, `ALTER TABLE `+m.table+` ADD COLUMN `+m.column+` `+m.definition); err != nil {
			return fmt.Errorf("additive column migration %s.%s: %w", m.table, m.column, err)
		}
	}
	// Seed historical daily scopes once. INSERT OR IGNORE keeps an existing
	// additive ledger authoritative on every later startup.
	if _, err := conn.ExecContext(ctx, `INSERT OR IGNORE INTO money_budget (scope, amount, updated_at)
		SELECT 'daily:' || day, SUM(estimated_cost), COALESCE(MAX(updated_at), '')
		FROM session_stats WHERE day <> '' GROUP BY day`); err != nil {
		return fmt.Errorf("seed legacy money budget: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	// The pool intentionally has one connection. Release it before the FTS
	// bootstrap below or those statements wait forever for the connection this
	// migration is still holding. The deferred Close is harmless after this.
	if err := conn.Close(); err != nil {
		return err
	}
	s.initFTS()
	s.initSearchIndex()
	return nil
}

// sqlQuerier is implemented by *sql.DB, *sql.Conn and *sql.Tx.
type sqlQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// hasColumn checks SQLite's live schema rather than relying on parsing an ALTER
// error. Identifiers are internal constants, never user input.
func hasColumn(db sqlQuerier, table, column string) (bool, error) {
	rows, err := db.QueryContext(context.Background(), `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// initSearchIndex creates the index that lets substring search stop early.
//
// It is not in the statement list above because it is the one migration that
// builds an index over data that already exists: on a large database it holds
// the write lock for a moment, and a concurrent CLI or desktop write can make
// it fail. Failing the whole migration would mean the app refuses to start over
// an optimization, so this degrades search to "slow" and says so, the same way
// initFTS degrades to LIKE.
func (s *Store) initSearchIndex() {
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_messages_timestamp ON messages(timestamp)`); err != nil {
		log.Printf("warning: search index unavailable, searches over short queries will be slow: %v", err)
	}
}

// initFTS builds the full-text index used by SearchMessagesFiltered.
//
// It is deliberately best-effort: SQLite builds without FTS5 simply keep the
// LIKE path, so search never becomes a startup failure. The index is external
// content (messages is the source of truth) with the trigram tokenizer —
// unicode61 treats a whole CJK sentence as one token, which makes Chinese
// search useless.
func (s *Store) initFTS() {
	stmts := []string{
		`CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
			content,
			content='messages',
			content_rowid='rowid',
			tokenize='trigram'
		)`,
		`CREATE TRIGGER IF NOT EXISTS messages_fts_ai AFTER INSERT ON messages BEGIN
			INSERT INTO messages_fts(rowid, content) VALUES (new.rowid, new.content);
		END`,
		`CREATE TRIGGER IF NOT EXISTS messages_fts_ad AFTER DELETE ON messages BEGIN
			INSERT INTO messages_fts(messages_fts, rowid, content) VALUES('delete', old.rowid, old.content);
		END`,
		`CREATE TRIGGER IF NOT EXISTS messages_fts_au AFTER UPDATE ON messages BEGIN
			INSERT INTO messages_fts(messages_fts, rowid, content) VALUES('delete', old.rowid, old.content);
			INSERT INTO messages_fts(rowid, content) VALUES (new.rowid, new.content);
		END`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			log.Printf("warning: FTS5 unavailable, falling back to LIKE search: %v", err)
			s.fts = false
			return
		}
	}

	// Backfill exactly once for databases created before FTS existed. Triggers
	// keep new rows in sync afterwards.
	var marker string
	err := s.db.QueryRow(`SELECT value FROM config WHERE key = 'fts_rebuilt_v1'`).Scan(&marker)
	if err == sql.ErrNoRows {
		if _, err := s.db.Exec(`INSERT INTO messages_fts(messages_fts) VALUES('rebuild')`); err != nil {
			log.Printf("warning: FTS5 backfill failed, falling back to LIKE search: %v", err)
			s.fts = false
			return
		}
		if _, err := s.db.Exec(`INSERT INTO config(key, value, updated_at) VALUES('fts_rebuilt_v1', '1', ?)`,
			time.Now().UTC().Format(time.RFC3339)); err != nil {
			log.Printf("warning: FTS5 backfill marker not persisted: %v", err)
		}
	}
	s.fts = true
}

// ============================================================================
// Session CRUD
// ============================================================================

// sqlExecer is implemented by both *sql.DB and *sql.Tx. It lets session and
// message inserts share one encoding path inside an atomic fork transaction.
type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func (s *Store) Create(sess *types.Session) error {
	return s.insertSession(s.db, sess)
}

func (s *Store) insertSession(exec sqlExecer, sess *types.Session) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if sess.ID == "" {
		sess.ID = fmt.Sprintf("%x", time.Now().UnixNano())
	}
	sess.CreatedAt = time.Now()
	sess.UpdatedAt = time.Now()

	metaJSON, err := json.Marshal(sess.Metadata)
	if err != nil {
		return fmt.Errorf("marshal session metadata: %w", err)
	}

	_, err = exec.Exec(`INSERT INTO sessions
		(id, title, model_id, provider_name, metadata, total_input_tokens,
			total_output_tokens, total_cache_hits, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.ID, sess.Title, sess.ModelID, sess.ProviderName, string(metaJSON),
		sess.TotalTokens.PromptTokens, sess.TotalTokens.CompletionTokens,
		sess.TotalTokens.CacheHitTokens, now, now,
	)
	return err
}

// CreateWithMessages persists a session shell and its complete transcript in
// one transaction. Session forks use this so a failed copy cannot leave an
// empty or half-populated branch behind.
func (s *Store) CreateWithMessages(sess *types.Session) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.insertSession(tx, sess); err != nil {
		return err
	}
	for i := range sess.Messages {
		if err := s.insertMessage(tx, sess.ID, &sess.Messages[i]); err != nil {
			return fmt.Errorf("insert fork message %d: %w", i, err)
		}
	}
	return tx.Commit()
}

func (s *Store) Get(id string) (*types.Session, error) {
	row := s.db.QueryRow(`SELECT id, title, model_id, provider_name, metadata,
		total_input_tokens, total_output_tokens, total_cache_hits, created_at, updated_at
		FROM sessions WHERE id = ?`, id)

	sess := &types.Session{}
	var metaJSON string
	var createdAt, updatedAt string
	err := row.Scan(&sess.ID, &sess.Title, &sess.ModelID, &sess.ProviderName, &metaJSON,
		&sess.TotalTokens.PromptTokens, &sess.TotalTokens.CompletionTokens,
		&sess.TotalTokens.CacheHitTokens, &createdAt, &updatedAt)
	if err != nil {
		return nil, fmt.Errorf("get session %q: %w", id, err)
	}

	sess.TotalTokens.TotalTokens = sess.TotalTokens.PromptTokens + sess.TotalTokens.CompletionTokens
	warnDecode("session metadata", json.Unmarshal([]byte(metaJSON), &sess.Metadata))
	sess.CreatedAt, err = time.Parse(time.RFC3339, createdAt)
	if err != nil {
		log.Printf("warning: failed to parse created_at %q: %v", createdAt, err)
	}
	sess.UpdatedAt, err = time.Parse(time.RFC3339, updatedAt)
	if err != nil {
		log.Printf("warning: failed to parse updated_at %q: %v", updatedAt, err)
	}

	// Load messages
	messages, err := s.loadMessages(id)
	if err != nil {
		return nil, fmt.Errorf("load messages for session %q: %w", id, err)
	}
	sess.Messages = messages

	return sess, nil
}

func (s *Store) List(limit, offset int) ([]types.Session, error) {
	// CRITICAL: With SetMaxOpenConns(1), we cannot call loadMessages()
	// while the rows cursor is open — the cursor holds the only connection
	// and loadMessages() would block forever, deadlocking the entire store.
	// Fix: collect all sessions first, close the cursor, THEN load messages.
	rows, err := s.db.Query(`SELECT id, title, model_id, provider_name, metadata,
		total_input_tokens, total_output_tokens, total_cache_hits, created_at, updated_at
		FROM sessions ORDER BY updated_at DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}

	var sessions []types.Session
	for rows.Next() {
		var sess types.Session
		var metaJSON, createdAt, updatedAt string
		if err := rows.Scan(&sess.ID, &sess.Title, &sess.ModelID, &sess.ProviderName, &metaJSON,
			&sess.TotalTokens.PromptTokens, &sess.TotalTokens.CompletionTokens,
			&sess.TotalTokens.CacheHitTokens, &createdAt, &updatedAt); err != nil {
			rows.Close()
			return sessions, fmt.Errorf("scan session row: %w", err)
		}

		sess.TotalTokens.TotalTokens = sess.TotalTokens.PromptTokens + sess.TotalTokens.CompletionTokens
		warnDecode("session metadata", json.Unmarshal([]byte(metaJSON), &sess.Metadata))
		sess.CreatedAt, err = time.Parse(time.RFC3339, createdAt)
		if err != nil {
			log.Printf("warning: failed to parse created_at %q: %v", createdAt, err)
		}
		sess.UpdatedAt, err = time.Parse(time.RFC3339, updatedAt)
		if err != nil {
			log.Printf("warning: failed to parse updated_at %q: %v", updatedAt, err)
		}
		sessions = append(sessions, sess)
	}
	rows.Close() // Release the connection BEFORE loading messages!

	if err := rows.Err(); err != nil {
		return sessions, fmt.Errorf("iterate session rows: %w", err)
	}

	// NOTE: Intentionally do NOT load message bodies here. Returning full
	// histories for every session (up to `limit`) made the sessions list API
	// load potentially very large message payloads on startup and on every
	// list refresh — a genuine freeze with many/long sessions (the UI would
	// block waiting for the response, then have to parse/serialize it). The
	// desktop lazily loads a session's messages via GET /api/sessions/{id}
	// when that session is actually opened.
	return sessions, nil
}

func (s *Store) Update(sess *types.Session) error {
	now := time.Now().UTC().Format(time.RFC3339)
	metaJSON, err := json.Marshal(sess.Metadata)
	if err != nil {
		return fmt.Errorf("marshal session metadata: %w", err)
	}

	_, err = s.db.Exec(`UPDATE sessions SET
		title = ?, model_id = ?, provider_name = ?, metadata = ?,
		total_input_tokens = ?, total_output_tokens = ?, total_cache_hits = ?,
		updated_at = ?
		WHERE id = ?`,
		sess.Title, sess.ModelID, sess.ProviderName, string(metaJSON),
		sess.TotalTokens.PromptTokens, sess.TotalTokens.CompletionTokens,
		sess.TotalTokens.CacheHitTokens, now, sess.ID,
	)
	return err
}

func (s *Store) Delete(id string) error {
	// Cascade: the messages table declares ON DELETE CASCADE, but databases
	// created before that constraint was added still carry an older schema
	// (CREATE TABLE IF NOT EXISTS never retrofits), so the rows are deleted by
	// hand rather than relying on it. One transaction either way, so a crash
	// can never leave the pair half-deleted.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit
	if _, err := tx.Exec(`DELETE FROM messages WHERE session_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ============================================================================
// Message operations
// ============================================================================

func (s *Store) AppendMessage(sessionID string, msg types.Message) error {
	return s.insertMessage(s.db, sessionID, &msg)
}

func (s *Store) insertMessage(exec sqlExecer, sessionID string, msg *types.Message) error {
	// Defensive ID generation: the column is PRIMARY KEY, so two empty-ID
	// inserts collide with "UNIQUE constraint failed" and the second row is
	// lost. Callers normally assign IDs (engine.appendPersisted does), this
	// backstop keeps direct store users (tests, REST fallbacks) safe too.
	if msg.ID == "" {
		msg.ID = fmt.Sprintf("msg-%x-%04x", time.Now().UnixNano(), rand.Uint32()&0xffff)
	}
	now := msg.Timestamp.Format(time.RFC3339)
	if msg.Timestamp.IsZero() {
		now = time.Now().UTC().Format(time.RFC3339)
	}

	toolCallsJSON, err := json.Marshal(msg.ToolCalls)
	if err != nil {
		return fmt.Errorf("marshal message tool calls: %w", err)
	}
	attachmentsJSON, err := json.Marshal(msg.Attachments)
	if err != nil {
		return fmt.Errorf("marshal message attachments: %w", err)
	}

	_, err = exec.Exec(`INSERT INTO messages
		(id, session_id, role, content, tool_calls, tool_id, timestamp,
			token_count, cache_hit, model, finish_reason, attachments, thinking, thinking_signature)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		msg.ID, sessionID, string(msg.Role), msg.Content, string(toolCallsJSON),
		msg.ToolID, now, msg.Metadata.TokenCount,
		boolToInt(msg.Metadata.CacheHit), msg.Metadata.Model, msg.Metadata.FinishReason,
		string(attachmentsJSON), msg.Thinking, msg.ThinkingSignature,
	)
	return err
}

// UpdateMessage updates a single message's role/content in place. It is used
// by the desktop "shell" helper to persist a tool message after its result
// arrives, so the same edit shows up in the CLI and desktop.
func (s *Store) UpdateMessage(sessionID string, msg types.Message) error {
	now := msg.Timestamp.Format(time.RFC3339)
	if msg.Timestamp.IsZero() {
		now = time.Now().UTC().Format(time.RFC3339)
	}

	toolCallsJSON, err := json.Marshal(msg.ToolCalls)
	if err != nil {
		return fmt.Errorf("marshal message tool calls: %w", err)
	}
	attachmentsJSON, err := json.Marshal(msg.Attachments)
	if err != nil {
		return fmt.Errorf("marshal message attachments: %w", err)
	}

	res, err := s.db.Exec(`UPDATE messages SET role=?, content=?, tool_calls=?, tool_id=?, timestamp=?,
		token_count=?, cache_hit=?, model=?, finish_reason=?, attachments=?, thinking=?, thinking_signature=?
		WHERE id=? AND session_id=?`,
		string(msg.Role), msg.Content, string(toolCallsJSON), msg.ToolID, now,
		msg.Metadata.TokenCount, boolToInt(msg.Metadata.CacheHit), msg.Metadata.Model,
		msg.Metadata.FinishReason, string(attachmentsJSON), msg.Thinking, msg.ThinkingSignature, msg.ID, sessionID)
	if err != nil {
		return fmt.Errorf("update message: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("message %q not found in session %q", msg.ID, sessionID)
	}
	return nil
}

// DeleteMessage removes a single message from a session (used by desktop
// regenerate to drop the stale assistant reply before re-sending).
func (s *Store) DeleteMessage(sessionID, msgID string) error {
	if _, err := s.db.Exec(`DELETE FROM messages WHERE id=? AND session_id=?`, msgID, sessionID); err != nil {
		return fmt.Errorf("delete message: %w", err)
	}
	return nil
}

// ClearMessages wipes every message of a session but keeps the session shell,
// so the cleared conversation is shared identically across all three UIs.
func (s *Store) ClearMessages(sessionID string) error {
	if _, err := s.db.Exec(`DELETE FROM messages WHERE session_id=?`, sessionID); err != nil {
		return fmt.Errorf("clear messages: %w", err)
	}
	return nil
}

func (s *Store) loadMessages(sessionID string) ([]types.Message, error) {
	rows, err := s.db.Query(`SELECT id, role, content, tool_calls, tool_id, timestamp,
		token_count, cache_hit, model, finish_reason, attachments, thinking, thinking_signature
		FROM messages WHERE session_id = ? ORDER BY timestamp ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var messages []types.Message
	for rows.Next() {
		var msg types.Message
		var tcJSON, attachmentsJSON, ts string
		var cacheHit int
		if err := rows.Scan(&msg.ID, &msg.Role, &msg.Content, &tcJSON, &msg.ToolID, &ts,
			&msg.Metadata.TokenCount, &cacheHit, &msg.Metadata.Model, &msg.Metadata.FinishReason,
			&attachmentsJSON, &msg.Thinking, &msg.ThinkingSignature); err != nil {
			return messages, fmt.Errorf("scan message row: %w", err)
		}

		msg.Metadata.CacheHit = cacheHit != 0
		msg.Timestamp, err = time.Parse(time.RFC3339, ts)
		if err != nil {
			log.Printf("warning: failed to parse message timestamp %q: %v", ts, err)
		}
		warnDecode("message tool_calls", json.Unmarshal([]byte(tcJSON), &msg.ToolCalls))
		if attachmentsJSON != "" {
			warnDecode("message attachments", json.Unmarshal([]byte(attachmentsJSON), &msg.Attachments))
		}
		messages = append(messages, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate message rows: %w", err)
	}

	return messages, nil
}

// SearchOptions narrows a message search. Zero values mean "no restriction".
type SearchOptions struct {
	Query     string
	SessionID string
	Role      string
	From      time.Time
	To        time.Time
	Limit     int
}

// SearchMessages searches message content across all sessions using LIKE.
// Kept for callers that only need the simple form; new code should prefer
// SearchMessagesFiltered.
func (s *Store) SearchMessages(query string, limit int) ([]types.SearchResult, error) {
	return s.SearchMessagesFiltered(SearchOptions{Query: query, Limit: limit})
}

// SearchMessagesFiltered runs a ranked full-text search when FTS5 is
// available, and falls back to LIKE otherwise. FTS5's trigram tokenizer needs
// at least three characters, so shorter queries always take the LIKE path.
func (s *Store) SearchMessagesFiltered(opts SearchOptions) ([]types.SearchResult, error) {
	query := strings.TrimSpace(opts.Query)
	if query == "" {
		return []types.SearchResult{}, nil
	}
	limit := opts.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	// A search must never be able to hold the app hostage: it runs on its own
	// pool, under a deadline, and both paths below are written so the index can
	// stop early instead of sorting every match.
	timeout := s.searchTimeout
	if timeout <= 0 {
		timeout = searchTimeoutDefault
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if s.fts && len([]rune(query)) >= 3 {
		results, err := s.searchFTS(ctx, query, opts, limit)
		if err == nil {
			return results, nil
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("search timed out after %s", timeout)
		}
		// A malformed query (or an index built by an older SQLite) must not
		// break search entirely — degrade to the substring scan.
		log.Printf("warning: FTS search failed, falling back to LIKE: %v", err)
	}
	results, err := s.searchLike(ctx, query, opts, limit)
	if err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("search timed out after %s (short queries cannot use the index)", timeout)
	}
	return results, err
}

// likeEscape makes the user's text a literal LIKE pattern. Without it a query
// of "100%" matches every row and "a_b" matches "axb" — the user sees results
// they never asked for, with no way to search for those characters literally.
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func (s *Store) searchLike(ctx context.Context, query string, opts SearchOptions, limit int) ([]types.SearchResult, error) {
	sqlText, args := likeSearchQuery(query, opts, limit)
	rows, err := s.searchHandle().QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("search messages: %w", err)
	}
	defer rows.Close()
	return scanSearchRows(rows, query)
}

// likeSearchQuery builds the substring-search statement. Split out so tests can
// assert its query plan: the index scan that keeps this fast is a property of
// the SQL and the schema together, and silently losing it is invisible at
// runtime until someone's search takes half a minute.
func likeSearchQuery(query string, opts SearchOptions, limit int) (string, []any) {
	where := []string{`m.content LIKE ? ESCAPE '\'`}
	args := []any{"%" + likeEscape(query) + "%"}
	if opts.SessionID != "" {
		where = append(where, "m.session_id = ?")
		args = append(args, opts.SessionID)
	}
	if opts.Role != "" {
		where = append(where, "m.role = ?")
		args = append(args, opts.Role)
	}
	if !opts.From.IsZero() {
		where = append(where, "m.timestamp >= ?")
		args = append(args, opts.From.UTC().Format(time.RFC3339))
	}
	if !opts.To.IsZero() {
		where = append(where, "m.timestamp <= ?")
		args = append(args, opts.To.UTC().Format(time.RFC3339))
	}
	args = append(args, limit)
	return `SELECT m.id, m.session_id, COALESCE(s.title, ''), m.role, m.content, m.timestamp
		FROM messages m
		LEFT JOIN sessions s ON m.session_id = s.id
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY m.timestamp DESC
		LIMIT ?`, args
}

func (s *Store) searchFTS(ctx context.Context, query string, opts SearchOptions, limit int) ([]types.SearchResult, error) {
	sqlText, args := ftsSearchQuery(query, opts, limit)
	rows, err := s.searchHandle().QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSearchRows(rows, query)
}

// ftsSearchQuery builds the full-text statement. See likeSearchQuery for why it
// is a separate function.
//
// Order by the FTS rowid, not bm25(). Ranking is the obvious choice, but
// scoring requires visiting every match before LIMIT can apply, so a common
// term paid for all 33k of them — 4.2s where this takes milliseconds. The FTS
// index emits rowids in order, so SQLite stops at LIMIT rows. Triggers write
// messages.rowid into the index, so newest-first here is newest-message-first,
// and for an exact phrase match across chat logs there is little relevance
// signal left to rank on.
func ftsSearchQuery(query string, opts SearchOptions, limit int) (string, []any) {
	// Quote the whole query as a phrase: raw FTS syntax (a stray `-` or `:`)
	// would otherwise be parsed as an operator and error out. Doubling embedded
	// quotes is the documented escape.
	match := `"` + strings.ReplaceAll(query, `"`, `""`) + `"`

	where := []string{"messages_fts MATCH ?"}
	args := []any{match}
	if opts.SessionID != "" {
		where = append(where, "m.session_id = ?")
		args = append(args, opts.SessionID)
	}
	if opts.Role != "" {
		where = append(where, "m.role = ?")
		args = append(args, opts.Role)
	}
	if !opts.From.IsZero() {
		where = append(where, "m.timestamp >= ?")
		args = append(args, opts.From.UTC().Format(time.RFC3339))
	}
	if !opts.To.IsZero() {
		where = append(where, "m.timestamp <= ?")
		args = append(args, opts.To.UTC().Format(time.RFC3339))
	}
	args = append(args, limit)
	return `SELECT m.id, m.session_id, COALESCE(s.title, ''), m.role, m.content, m.timestamp
		FROM messages_fts
		JOIN messages m ON m.rowid = messages_fts.rowid
		LEFT JOIN sessions s ON m.session_id = s.id
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY messages_fts.rowid DESC
		LIMIT ?`, args
}

func scanSearchRows(rows *sql.Rows, query string) ([]types.SearchResult, error) {
	var results []types.SearchResult
	qLower := strings.ToLower(query)
	for rows.Next() {
		var r types.SearchResult
		var ts string
		if err := rows.Scan(&r.MessageID, &r.SessionID, &r.SessionTitle,
			&r.Role, &r.Content, &ts); err != nil {
			return nil, fmt.Errorf("scan search result: %w", err)
		}
		r.Timestamp = parseStoredTime("search result timestamp", ts)
		r.MatchPos = strings.Index(strings.ToLower(r.Content), qLower)
		results = append(results, r)
	}
	return results, rows.Err()
}

// ============================================================================
// Token statistics
// ============================================================================

// TotalTokens returns aggregate token usage across all sessions.
func (s *Store) TotalTokens() (types.TokenUsage, error) {
	row := s.db.QueryRow(`SELECT
		COALESCE(SUM(total_input_tokens), 0),
		COALESCE(SUM(total_output_tokens), 0),
		COALESCE(SUM(total_cache_hits), 0)
		FROM sessions`)

	var usage types.TokenUsage
	err := row.Scan(&usage.PromptTokens, &usage.CompletionTokens, &usage.CacheHitTokens)
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	return usage, err
}

// SessionStatSnapshot is a flattened, persistable view of one session's
// token-optimization stats. Keeping it as a plain struct (rather than the
// raw tokenopt.Stats JSON) lets the store SUM columns directly for the
// global dashboard without parsing JSON per row.
type SessionStatSnapshot struct {
	SessionID          string
	TokensSaved        int
	CacheHitTokens     int
	EstimatedCost      float64
	EstimatedSavedCost float64
	CacheHitRate       float64
}

// UpsertSessionStats persists (or replaces) one session's token stats so the
// global dashboard survives restarts and aggregates across sessions.
func (s *Store) UpsertSessionStats(snap SessionStatSnapshot) error {
	now := time.Now().UTC()
	day := now.Format("2006-01-02")
	_, err := s.db.Exec(`INSERT INTO session_stats
		(session_id, tokens_saved, cache_hit_tokens, estimated_cost, estimated_saved_cost, cache_hit_rate, day, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			tokens_saved = excluded.tokens_saved,
			cache_hit_tokens = excluded.cache_hit_tokens,
			estimated_cost = excluded.estimated_cost,
			estimated_saved_cost = excluded.estimated_saved_cost,
			cache_hit_rate = excluded.cache_hit_rate,
			day = excluded.day,
			updated_at = excluded.updated_at`,
		snap.SessionID, snap.TokensSaved, snap.CacheHitTokens,
		snap.EstimatedCost, snap.EstimatedSavedCost, snap.CacheHitRate, day, now.Format(time.RFC3339),
	)
	return err
}

// DayAgg is one day's slice of the token-savings trend.
type DayAgg struct {
	Day         string  `json:"day"`
	TokensSaved int     `json:"tokens_saved"`
	SavedCost   float64 `json:"saved_cost"`
}

// GlobalAgg is the cross-session aggregate shown on the global dashboard tab.
type GlobalAgg struct {
	Sessions         int      `json:"sessions"`
	TotalTokensSaved int      `json:"total_tokens_saved"`
	TotalCacheHits   int      `json:"total_cache_hit_tokens"`
	TotalCost        float64  `json:"total_cost"`
	TotalSavedCost   float64  `json:"total_saved_cost"`
	AvgCacheHitRate  float64  `json:"avg_cache_hit_rate"`
	Trend            []DayAgg `json:"trend"`
}

// GlobalStats aggregates all persisted session stats into a single summary
// plus a per-day savings trend for the dashboard chart.
func (s *Store) GlobalStats() (GlobalAgg, error) {
	var agg GlobalAgg
	row := s.db.QueryRow(`SELECT
		COUNT(*),
		COALESCE(SUM(tokens_saved), 0),
		COALESCE(SUM(cache_hit_tokens), 0),
		COALESCE(SUM(estimated_cost), 0),
		COALESCE(SUM(estimated_saved_cost), 0),
		COALESCE(AVG(cache_hit_rate), 0)
		FROM session_stats`)
	if err := row.Scan(&agg.Sessions, &agg.TotalTokensSaved, &agg.TotalCacheHits,
		&agg.TotalCost, &agg.TotalSavedCost, &agg.AvgCacheHitRate); err != nil {
		return agg, err
	}

	rows, err := s.db.Query(`SELECT day,
		COALESCE(SUM(tokens_saved), 0),
		COALESCE(SUM(estimated_saved_cost), 0)
		FROM session_stats
		GROUP BY day ORDER BY day ASC`)
	if err != nil {
		return agg, err
	}
	defer rows.Close()
	for rows.Next() {
		var d DayAgg
		if err := rows.Scan(&d.Day, &d.TokensSaved, &d.SavedCost); err != nil {
			return agg, err
		}
		agg.Trend = append(agg.Trend, d)
	}
	return agg, rows.Err()
}

// DailyCost returns the total estimated spend attributed to the given UTC day
// (YYYY-MM-DD), summed across all sessions whose stats row was last updated
// on that day. This matches the dashboard's day attribution: a session that
// spans midnight is re-attributed whole to the day of its last update.
func (s *Store) DailyCost(day string) (float64, error) {
	var total float64
	err := s.db.QueryRow(`SELECT COALESCE(SUM(estimated_cost), 0)
		FROM session_stats WHERE day = ?`, day).Scan(&total)
	return total, err
}

// AddMoneySpend atomically increments both the session lifetime counter and
// the UTC-day counter. The two UPSERTs share a transaction, so a crash cannot
// record spend in one scope but not the other.
func (s *Store) AddMoneySpend(sessionID string, cost float64, day string) error {
	if cost <= 0 {
		return nil
	}
	if sessionID == "" || day == "" {
		return fmt.Errorf("money spend requires session and day")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Format(time.RFC3339)
	for _, scope := range []string{"session:" + sessionID, "daily:" + day} {
		if _, err := tx.Exec(`INSERT INTO money_budget (scope, amount, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(scope) DO UPDATE SET
				amount = money_budget.amount + excluded.amount,
				updated_at = excluded.updated_at`, scope, cost, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MoneySpend returns session-lifetime and UTC-day spend. Legacy session_stats
// rows are included via MAX (never added) so upgrading does not reset an
// already-enforced budget or double-count rounds also written to the ledger.
func (s *Store) MoneySpend(sessionID, day string) (sessionCost, dailyCost float64, err error) {
	if err = s.db.QueryRow(`SELECT COALESCE(amount, 0) FROM money_budget WHERE scope = ?`,
		"session:"+sessionID).Scan(&sessionCost); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	err = nil
	if err = s.db.QueryRow(`SELECT COALESCE(amount, 0) FROM money_budget WHERE scope = ?`,
		"daily:"+day).Scan(&dailyCost); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	err = nil
	var legacySession float64
	if err = s.db.QueryRow(`SELECT COALESCE(estimated_cost, 0) FROM session_stats WHERE session_id = ?`,
		sessionID).Scan(&legacySession); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	err = nil
	if legacySession > sessionCost {
		sessionCost = legacySession
	}

	// session_stats.estimated_cost is a session-lifetime cumulative value, not
	// a daily delta. Once a daily ledger row exists it is authoritative; taking
	// MAX with a continued session's cumulative stats would carry yesterday's
	// spend into today and could block the new day immediately. Legacy daily
	// snapshots are only a fallback for days that predate the ledger.
	var hasDailyLedger bool
	if err = s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM money_budget WHERE scope = ?)`,
		"daily:"+day).Scan(&hasDailyLedger); err != nil {
		return
	}
	if !hasDailyLedger {
		var legacyDaily float64
		if err = s.db.QueryRow(`SELECT COALESCE(SUM(estimated_cost), 0) FROM session_stats WHERE day = ?`,
			day).Scan(&legacyDaily); err != nil {
			return
		}
		if legacyDaily > dailyCost {
			dailyCost = legacyDaily
		}
	}
	return sessionCost, dailyCost, nil
}

// DailyBudgetCost is the ledger's authoritative daily value, with legacy
// dashboard snapshots as a floor for databases created before the ledger.
func (s *Store) DailyBudgetCost(day string) (float64, error) {
	_, daily, err := s.MoneySpend("", day)
	return daily, err
}

// ============================================================================
// Config storage
// ============================================================================

func (s *Store) GetConfig(key string) (string, bool) {
	row := s.db.QueryRow(`SELECT value FROM config WHERE key = ?`, key)
	var value string
	if err := row.Scan(&value); err != nil {
		return "", false
	}
	return value, true
}

func (s *Store) SetConfig(key, value string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.Exec(`INSERT OR REPLACE INTO config (key, value, updated_at)
		VALUES (?, ?, ?)`, key, value, now)
	return err
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ============================================================================
// Workspaces
// ============================================================================

// Workspace groups related sessions under a named, path-scoped container —
// the desktop analogue of an IDE project window. session_ids is a JSON array
// so the (ordered) membership survives restarts.
type Workspace struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	SessionIDs []string  `json:"session_ids"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// CreateWorkspace inserts a workspace and returns the stored row. The ID and
// timestamps are generated here, so callers never need a read-back to learn
// what was actually written.
func (s *Store) CreateWorkspace(w Workspace) (Workspace, error) {
	// RFC3339 is second-precision: truncating keeps the returned value
	// identical to what GetWorkspace parses back on a later read. The ID keeps
	// the full nanosecond clock so two workspaces made in the same second
	// cannot collide.
	wall := time.Now().UTC()
	now := wall.Truncate(time.Second)
	if w.ID == "" {
		w.ID = fmt.Sprintf("ws_%x", wall.UnixNano())
	}
	if w.SessionIDs == nil {
		w.SessionIDs = []string{}
	}
	ids, err := json.Marshal(w.SessionIDs)
	if err != nil {
		return w, fmt.Errorf("marshal session_ids: %w", err)
	}
	stamp := now.Format(time.RFC3339)
	if _, err := s.db.Exec(`INSERT INTO workspaces (id, name, path, session_ids, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		w.ID, w.Name, w.Path, string(ids), stamp, stamp); err != nil {
		return w, err
	}
	w.CreatedAt, w.UpdatedAt = now, now
	return w, nil
}

func (s *Store) ListWorkspaces() ([]Workspace, error) {
	rows, err := s.db.Query(`SELECT id, name, path, session_ids, created_at, updated_at
		FROM workspaces ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Workspace
	for rows.Next() {
		var w Workspace
		var idsJSON, createdAt, updatedAt string
		if err := rows.Scan(&w.ID, &w.Name, &w.Path, &idsJSON, &createdAt, &updatedAt); err != nil {
			return out, err
		}
		warnDecode("workspace session_ids", json.Unmarshal([]byte(idsJSON), &w.SessionIDs))
		w.CreatedAt = parseStoredTime("workspace created_at", createdAt)
		w.UpdatedAt = parseStoredTime("workspace updated_at", updatedAt)
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) GetWorkspace(id string) (*Workspace, error) {
	row := s.db.QueryRow(`SELECT id, name, path, session_ids, created_at, updated_at
		FROM workspaces WHERE id = ?`, id)
	var w Workspace
	var idsJSON, createdAt, updatedAt string
	if err := row.Scan(&w.ID, &w.Name, &w.Path, &idsJSON, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	warnDecode("workspace session_ids", json.Unmarshal([]byte(idsJSON), &w.SessionIDs))
	w.CreatedAt = parseStoredTime("workspace created_at", createdAt)
	w.UpdatedAt = parseStoredTime("workspace updated_at", updatedAt)
	return &w, nil
}

func (s *Store) UpdateWorkspace(w Workspace) error {
	ids, err := json.Marshal(w.SessionIDs)
	if err != nil {
		return fmt.Errorf("marshal session_ids: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.db.Exec(`UPDATE workspaces SET name = ?, path = ?, session_ids = ?, updated_at = ?
		WHERE id = ?`, w.Name, w.Path, string(ids), now, w.ID)
	return err
}

func (s *Store) DeleteWorkspace(id string) error {
	_, err := s.db.Exec(`DELETE FROM workspaces WHERE id = ?`, id)
	return err
}

// SetWorkspaceSessions replaces the ordered session membership of a workspace.
func (s *Store) SetWorkspaceSessions(id string, sessionIDs []string) error {
	ids, err := json.Marshal(sessionIDs)
	if err != nil {
		return fmt.Errorf("marshal session_ids: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.db.Exec(`UPDATE workspaces SET session_ids = ?, updated_at = ? WHERE id = ?`,
		string(ids), now, id)
	return err
}

// AddSessionToWorkspace appends a single session to a workspace's membership
// without clobbering existing sessions. Used when a new session is created
// under the active workspace (deep session↔workspace binding). Dedupes so
// repeated calls are idempotent.
func (s *Store) AddSessionToWorkspace(id string, sessionID string) error {
	ws, err := s.GetWorkspace(id)
	if err != nil {
		return err
	}
	for _, sid := range ws.SessionIDs {
		if sid == sessionID {
			return nil // already a member — idempotent
		}
	}
	ws.SessionIDs = append(ws.SessionIDs, sessionID)
	ids, err := json.Marshal(ws.SessionIDs)
	if err != nil {
		return fmt.Errorf("marshal session_ids: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.db.Exec(`UPDATE workspaces SET session_ids = ?, updated_at = ? WHERE id = ?`,
		string(ids), now, id)
	return err
}

// ============================================================================
// Automations (scheduled tasks) — WorkBuddy-style
// ============================================================================

// LoadAutomations returns all persisted automation tasks.
func (s *Store) LoadAutomations() ([]scheduler.Task, error) {
	rows, err := s.db.Query(`SELECT id, name, prompt, schedule, enabled, last_run, next_run, created_at, updated_at FROM automations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scheduler.Task
	for rows.Next() {
		var t scheduler.Task
		var enabled int
		var lastRun, nextRun, createdAt, updatedAt string
		if err := rows.Scan(&t.ID, &t.Name, &t.Prompt, &t.Schedule, &enabled,
			&lastRun, &nextRun, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		en := enabled != 0
		t.Enabled = &en
		t.LastRun = parseStoredTime("automation last_run", lastRun)
		t.NextRun = parseStoredTime("automation next_run", nextRun)
		t.CreatedAt = parseStoredTime("automation created_at", createdAt)
		t.UpdatedAt = parseStoredTime("automation updated_at", updatedAt)
		out = append(out, t)
	}
	return out, rows.Err()
}

// SaveAutomation inserts or replaces an automation task.
func (s *Store) SaveAutomation(t scheduler.Task) error {
	// nil means enabled (see scheduler.Task.Enabled).
	enabled := 1
	if t.Enabled != nil && !*t.Enabled {
		enabled = 0
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO automations
		(id, name, prompt, schedule, enabled, last_run, next_run, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, t.Prompt, t.Schedule, enabled,
		rf3339(t.LastRun), rf3339(t.NextRun), rf3339(t.CreatedAt), rf3339(t.UpdatedAt))
	return err
}

// DeleteAutomation removes a task and its run history.
func (s *Store) DeleteAutomation(id string) error {
	if _, err := s.db.Exec(`DELETE FROM automation_runs WHERE task_id = ?`, id); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM automations WHERE id = ?`, id)
	return err
}

// RecoverInterruptedRuns closes runs left running by a previous process. The
// scheduler deliberately does not replay these prompts: completion at the
// provider may be unknown, and a retry could duplicate side effects and spend.
func (s *Store) RecoverInterruptedRuns(staleBefore time.Time) (int, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.db.Exec(`UPDATE automation_runs
		SET status = 'interrupted', finished_at = ?, error = ?
		WHERE status = 'running' AND started_at < ?`,
		now, "process exited before the run completed; not retried automatically", rf3339(staleBefore))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// AppendAutomationRun records one execution result.
func (s *Store) AppendAutomationRun(r scheduler.RunRecord) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO automation_runs
		(id, task_id, started_at, finished_at, status, output, error, tokens)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.TaskID, rf3339(r.StartedAt), rf3339(r.FinishedAt),
		r.Status, r.Output, r.Error, r.Tokens)
	return err
}

// ListAutomationRuns returns the most recent runs for a task.
func (s *Store) ListAutomationRuns(taskID string, limit int) ([]scheduler.RunRecord, error) {
	rows, err := s.db.Query(`SELECT id, task_id, started_at, finished_at, status, output, error, tokens
		FROM automation_runs WHERE task_id = ? ORDER BY started_at DESC LIMIT ?`, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scheduler.RunRecord
	for rows.Next() {
		var r scheduler.RunRecord
		var startedAt, finishedAt string
		if err := rows.Scan(&r.ID, &r.TaskID, &startedAt, &finishedAt,
			&r.Status, &r.Output, &r.Error, &r.Tokens); err != nil {
			return nil, err
		}
		r.StartedAt = parseStoredTime("run started_at", startedAt)
		r.FinishedAt = parseStoredTime("run finished_at", finishedAt)
		out = append(out, r)
	}
	return out, rows.Err()
}

// rf3339 renders a time as RFC3339 (empty for zero time), matching the rest
// of the store's serialization.
func rf3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// ============================================================================
// Cross-session agent messaging (Claude Code SendMessage parity)
// ============================================================================

// SendAgentMessage stores one message addressed to another session.
func (s *Store) SendAgentMessage(fromID, toID, body string) error {
	if strings.TrimSpace(fromID) == "" || strings.TrimSpace(toID) == "" {
		return fmt.Errorf("agent message needs from and to")
	}
	_, err := s.db.Exec(`INSERT INTO agent_messages (from_session, to_session, body, created_at)
		VALUES (?, ?, ?, ?)`, fromID, toID, body, rf3339(time.Now()))
	return err
}

// AgentInbox returns messages addressed to sessionID, newest first. When
// unreadOnly is set only un-read ones are returned (and marked read).
func (s *Store) AgentInbox(sessionID string, limit int, unreadOnly bool) ([]types.AgentMessage, error) {
	if limit <= 0 {
		limit = 20
	}
	q := `SELECT id, from_session, to_session, body, created_at, read_at
		FROM agent_messages WHERE to_session = ?`
	if unreadOnly {
		q += ` AND read_at = ''`
	}
	q += ` ORDER BY id DESC LIMIT ?`
	rows, err := s.db.Query(q, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []types.AgentMessage
	for rows.Next() {
		var m types.AgentMessage
		var created, readAt string
		if err := rows.Scan(&m.ID, &m.FromID, &m.ToID, &m.Body, &created, &readAt); err != nil {
			return nil, err
		}
		m.CreatedAt = parseStoredTime("agent message created_at", created)
		if readAt != "" {
			m.ReadAt = parseStoredTime("agent message read_at", readAt)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MarkAgentMessagesRead stamps all of a session's unread messages as read.
func (s *Store) MarkAgentMessagesRead(sessionID string) error {
	_, err := s.db.Exec(`UPDATE agent_messages SET read_at = ?
		WHERE to_session = ? AND read_at = ''`, rf3339(time.Now()), sessionID)
	return err
}

// PendingForwarded returns messages addressed to remote peers — targets of
// the form "peer/sessionID" (containing a slash). Oldest first, capped.
func (s *Store) PendingForwarded(limit int) ([]types.AgentMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT id, from_session, to_session, body, created_at
		FROM agent_messages WHERE to_session LIKE '%/%' ORDER BY id ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []types.AgentMessage
	for rows.Next() {
		var m types.AgentMessage
		var created string
		if err := rows.Scan(&m.ID, &m.FromID, &m.ToID, &m.Body, &created); err != nil {
			return nil, err
		}
		m.CreatedAt = parseStoredTime("agent message created_at", created)
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteAgentMessage drops one message row — used by the mesh forwarder once
// the peer ACKs delivery ("delivered = gone" keeps local SQLite clean).
func (s *Store) DeleteAgentMessage(id int64) error {
	_, err := s.db.Exec(`DELETE FROM agent_messages WHERE id = ?`, id)
	return err
}
