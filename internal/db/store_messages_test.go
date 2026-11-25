package db

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/types"
	_ "modernc.org/sqlite"
)

func TestStore_MessageRichFieldsRoundTrip(t *testing.T) {
	s := newTestStore(t)
	if err := s.Create(&types.Session{ID: "rich", Title: "rich message"}); err != nil {
		t.Fatal(err)
	}
	want := types.Message{
		ID:        "m-rich",
		Role:      types.RoleAssistant,
		Content:   "I inspected the image.",
		Timestamp: time.Now().UTC().Truncate(time.Second),
		Attachments: []types.Attachment{
			{Type: "image", MIMEType: "image/png", Data: "aGVsbG8=", Name: "diagram.png", AltText: "architecture"},
			{Type: "pdf", MIMEType: "application/pdf", Data: "JVBERi0=", Name: "spec.pdf"},
		},
		Thinking:          "The image shows a request flow.",
		ThinkingSignature: "signed-thinking-block",
	}
	if err := s.AppendMessage("rich", want); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	got, err := s.Get("rich")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(got.Messages))
	}
	if !reflect.DeepEqual(got.Messages[0], want) {
		t.Errorf("message round trip mismatch\n got: %#v\nwant: %#v", got.Messages[0], want)
	}

	want.Content = "Updated after tool execution"
	want.Thinking = "Updated reasoning"
	want.ThinkingSignature = "updated-signature"
	want.Attachments = want.Attachments[:1]
	if err := s.UpdateMessage("rich", want); err != nil {
		t.Fatalf("UpdateMessage: %v", err)
	}
	got, err = s.Get("rich")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Messages[0], want) {
		t.Errorf("updated message mismatch\n got: %#v\nwant: %#v", got.Messages[0], want)
	}
}

func TestStore_CreateWithMessagesAtomic(t *testing.T) {
	s := newTestStore(t)
	sess := &types.Session{
		ID: "forked", Title: "branch", TotalTokens: types.TokenUsage{PromptTokens: 12, CompletionTokens: 7},
		Messages: []types.Message{
			{ID: "fork-1", Role: types.RoleUser, Content: "one", Attachments: []types.Attachment{{Type: "image", MIMEType: "image/png", Data: "AA=="}}},
			{ID: "fork-2", Role: types.RoleAssistant, Content: "two", Thinking: "reason", ThinkingSignature: "sig"},
		},
	}
	if err := s.CreateWithMessages(sess); err != nil {
		t.Fatalf("CreateWithMessages: %v", err)
	}
	got, err := s.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 2 || got.Messages[1].ThinkingSignature != "sig" || len(got.Messages[0].Attachments) != 1 {
		t.Fatalf("fork transcript not persisted: %#v", got.Messages)
	}
	if got.TotalTokens.PromptTokens != 12 || got.TotalTokens.CompletionTokens != 7 {
		t.Fatalf("fork token totals not persisted: %#v", got.TotalTokens)
	}

	bad := &types.Session{ID: "partial", Messages: []types.Message{
		{ID: "ok", Role: types.RoleUser, Content: "first"},
		{ID: "ok", Role: types.RoleAssistant, Content: "duplicate id forces rollback"},
	}}
	if err := s.CreateWithMessages(bad); err == nil {
		t.Fatal("expected duplicate message ID to fail")
	}
	if _, err := s.Get("partial"); err == nil {
		t.Fatal("failed fork left a session shell behind")
	}
}

func TestStore_MigratesLegacyMessageColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec(`
		CREATE TABLE sessions (
			id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '',
			model_id TEXT NOT NULL DEFAULT '', provider_name TEXT NOT NULL DEFAULT '',
			metadata TEXT NOT NULL DEFAULT '{}', total_input_tokens INTEGER NOT NULL DEFAULT 0,
			total_output_tokens INTEGER NOT NULL DEFAULT 0, total_cache_hits INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE messages (
			id TEXT PRIMARY KEY, session_id TEXT NOT NULL, role TEXT NOT NULL,
			content TEXT NOT NULL DEFAULT '', tool_calls TEXT NOT NULL DEFAULT '[]',
			tool_id TEXT NOT NULL DEFAULT '', timestamp TEXT NOT NULL,
			token_count INTEGER NOT NULL DEFAULT 0, cache_hit INTEGER NOT NULL DEFAULT 0,
			model TEXT NOT NULL DEFAULT '', finish_reason TEXT NOT NULL DEFAULT '',
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
		);
		INSERT INTO sessions (id, title, created_at, updated_at)
		VALUES ('legacy', 'before migration', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO messages (id, session_id, role, content, timestamp)
		VALUES ('old', 'legacy', 'user', 'existing transcript', '2026-01-01T00:00:00Z');
	`)
	if closeErr := legacy.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatalf("create legacy database: %v", err)
	}

	s, err := New(Config{Path: path})
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}
	defer s.Close()
	got, err := s.Get("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 1 || got.Messages[0].Content != "existing transcript" {
		t.Fatalf("legacy transcript not preserved: %#v", got.Messages)
	}
	if got.Messages[0].Thinking != "" || got.Messages[0].ThinkingSignature != "" || len(got.Messages[0].Attachments) != 0 {
		t.Errorf("legacy row should have empty rich fields: %#v", got.Messages[0])
	}
	if err := s.AppendMessage("legacy", types.Message{
		ID: "new", Role: types.RoleAssistant, Content: "after migration",
		Attachments: []types.Attachment{{Type: "image", MIMEType: "image/jpeg", Data: "AA=="}},
		Thinking:    "reason", ThinkingSignature: "signature",
	}); err != nil {
		t.Fatalf("append after migration: %v", err)
	}
	if err := s.migrate(); err != nil {
		t.Fatalf("second migration: %v", err)
	}
}
