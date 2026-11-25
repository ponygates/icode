package sessionum

import (
	"fmt"
	"time"

	"github.com/ponygates/icode/internal/types"
)

// Fork branches a new, independent session from the first n messages of a
// source session (Claude Code / opencode style session fork). The fork shares
// the prefix history but diverges from there — later edits to either side do
// not affect the other. It is a pure store operation: no model call.
//
// n <= 0 clones the whole session. n > len(Messages) is clamped. The archived
// summary is NOT copied (the fork's prefix differs, so its summary is
// regenerated on its own exit).
func Fork(store types.SessionStore, srcID string, n int) (*types.Session, error) {
	if store == nil || srcID == "" {
		return nil, fmt.Errorf("fork: missing store or source session")
	}
	src, err := store.Get(srcID)
	if err != nil {
		return nil, fmt.Errorf("fork: source session: %w", err)
	}
	if n <= 0 {
		n = len(src.Messages)
	}
	if n > len(src.Messages) {
		n = len(src.Messages)
	}
	if n == 0 {
		return nil, fmt.Errorf("fork: source session has no messages to branch from")
	}

	forked := &types.Session{
		ID:           newSessionID(),
		Title:        "Fork: " + src.Title,
		ModelID:      src.ModelID,
		ProviderName: src.ProviderName,
		Messages:     append([]types.Message(nil), src.Messages[:n]...),
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
		TotalTokens:  src.TotalTokens,
	}
	// Message IDs are globally unique in SQLite. Never reuse the source IDs in
	// the branch, and keep the returned in-memory session in sync with the IDs
	// the store assigned.
	for i := range forked.Messages {
		forked.Messages[i].ID = fmt.Sprintf("msg-%x-%04x", time.Now().UnixNano(), i)
	}
	if atomic, ok := store.(interface {
		CreateWithMessages(*types.Session) error
	}); ok {
		if err := atomic.CreateWithMessages(forked); err != nil {
			return nil, fmt.Errorf("fork: create with messages: %w", err)
		}
		return forked, nil
	}

	// Compatibility path for in-memory/embedded stores. SQLite uses the atomic
	// branch above; here best-effort cleanup avoids exposing a partial branch.
	// Create with an empty shell first: some in-memory stores retain the slice
	// passed to Create, and pre-populating it would duplicate every message.
	shell := *forked
	shell.Messages = nil
	if err := store.Create(&shell); err != nil {
		return nil, fmt.Errorf("fork: create: %w", err)
	}
	forked.ID = shell.ID
	forked.CreatedAt = shell.CreatedAt
	forked.UpdatedAt = shell.UpdatedAt
	for i := range forked.Messages {
		if err := store.AppendMessage(forked.ID, forked.Messages[i]); err != nil {
			_ = store.Delete(forked.ID)
			return nil, fmt.Errorf("fork: copy message %d: %w", i, err)
		}
	}
	return forked, nil
}

// newSessionID mirrors the CLI's session id scheme.
func newSessionID() string {
	return fmt.Sprintf("%x", time.Now().UnixNano())
}
