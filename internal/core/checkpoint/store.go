// Package checkpoint provides shadow-git rewrite checkpoint system.
package checkpoint

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	executil "github.com/ponygates/icode/internal/executil"
)

type Store struct {
	mu        sync.Mutex
	sessionID string
	root      string
	gitDir    string
	workDir   string

	// redoStack remembers the shadow-git HEAD before each Rewind so /redo can
	// re-apply the rolled-back changes (opencode /undo /redo parity).
	// In-memory: a fresh process cannot redo a previous session's rewinds.
	redoStack []string
}

func Open(sessionID string) (*Store, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("checkpoint: %w", err)
	}
	root := filepath.Join(home, ".icode", "checkpoints", sanitize(sessionID))
	gitDir := filepath.Join(root, ".git")
	workDir := root
	s := &Store{sessionID: sessionID, root: root, gitDir: gitDir, workDir: workDir}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, fmt.Errorf("checkpoint mkdir: %w", err)
	}
	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		if _, e := s.gitCmd(context.Background(), "init"); e != nil {
			return nil, fmt.Errorf("checkpoint init: %w", e)
		}
		_, _ = s.gitCmd(context.Background(), "config", "user.name", "iCode")
		_, _ = s.gitCmd(context.Background(), "config", "user.email", "icode@local")
	}
	return s, nil
}

func (s *Store) Snapshot(ctx context.Context, msg string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.gitCmd(ctx, "add", "-A"); err != nil {
		return "", fmt.Errorf("checkpoint add: %w", err)
	}
	// The shadow worktree is intentionally empty (the checkpoint is a point
	// in the session timeline, not a copy of files), so `diff --cached`
	// would always report "no changes" and the old code skipped the commit
	// entirely — leaving List/Rewind with an empty repository forever.
	// Always record the marker commit instead.
	out, err := s.gitCmd(ctx, "commit", "--allow-empty", "-m", msg)
	if err != nil {
		return "", fmt.Errorf("checkpoint commit: %w\n%s", err, out)
	}
	hash, herr := s.gitCmd(ctx, "rev-parse", "HEAD")
	if herr != nil {
		log.Printf("[checkpoint] resolve HEAD after commit failed: %v", herr)
		return "", nil
	}
	return strings.TrimSpace(hash), nil
}

type Entry struct {
	Hash    string
	Message string
	When    time.Time
}

func (s *Store) List(ctx context.Context) ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A store that has not seen a snapshot yet has no HEAD; that is an empty
	// history, not an error the desktop should surface as a failure.
	if _, err := s.gitCmd(ctx, "rev-parse", "--verify", "HEAD"); err != nil {
		return nil, nil
	}
	out, err := s.gitCmd(ctx, "log", "--oneline", "--format=%H|%ct|%s")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var entries []Entry
	for _, line := range lines {
		parts := strings.SplitN(line, "|", 3)
		if len(parts) < 3 {
			continue
		}
		ts := parseUnix(parts[1])
		entries = append(entries, Entry{Hash: parts[0], When: time.Unix(ts, 0), Message: parts[2]})
	}
	return entries, nil
}

func (s *Store) Rewind(ctx context.Context, steps int) ([]string, error) {
	if steps <= 0 {
		return nil, fmt.Errorf("rewind steps must be positive, got %d", steps)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Remember the current HEAD so /redo can restore it. Only push after the
	// reset succeeds — a failed rewind must not leave a bogus redo entry.
	headOut, _ := s.gitCmd(ctx, "rev-parse", "HEAD")
	head := strings.TrimSpace(headOut)
	countOut, err := s.gitCmd(ctx, "rev-list", "--count", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("checkpoint count: %w", err)
	}
	totalN := 0
	fmt.Sscanf(strings.TrimSpace(countOut), "%d", &totalN)
	if steps >= totalN {
		steps = totalN - 1
	}
	if steps <= 0 {
		return nil, fmt.Errorf("not enough checkpoints to rewind")
	}
	filesOut, err := s.gitCmd(ctx, "diff", "--name-only", fmt.Sprintf("HEAD~%d", steps), "HEAD")
	if err != nil {
		return nil, fmt.Errorf("checkpoint diff: %w", err)
	}
	restored := strings.Fields(filesOut)
	// reset --hard (inside the shadow repo only) moves HEAD, index and the
	// shadow worktree together. The old reset --soft + checkout left the
	// worktree at the pre-rewind state, so the rewind never actually stuck.
	if _, err := s.gitCmd(ctx, "reset", "--hard", fmt.Sprintf("HEAD~%d", steps)); err != nil {
		return nil, fmt.Errorf("checkpoint reset: %w", err)
	}
	if head != "" {
		s.redoStack = append(s.redoStack, head)
	}
	return restored, nil
}

// Redo re-applies the most recently rewinded state (opencode /redo parity):
// restores the shadow-git HEAD that /rewind (or /undo) had rolled back from,
// without moving HEAD. No-op with an error when nothing was rewound in this
// process.
func (s *Store) Redo(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.redoStack)
	if n == 0 {
		return nil, fmt.Errorf("没有可重做的改动（先 /undo 或 /rewind 再 /redo）")
	}
	head := s.redoStack[n-1]
	filesOut, err := s.gitCmd(ctx, "diff", "--name-only", "HEAD", head)
	if err != nil {
		return nil, fmt.Errorf("redo diff: %w", err)
	}
	restored := strings.Fields(filesOut)
	// Only touch the shadow worktree when there is something to restore. With
	// an empty diff `git checkout head -- .` fails with "pathspec did not
	// match any file(s)", which used to surface as a spurious redo error.
	if len(restored) > 0 {
		if _, err := s.gitCmd(ctx, "checkout", head, "--", "."); err != nil {
			return nil, fmt.Errorf("redo checkout: %w", err)
		}
	}
	s.redoStack = s.redoStack[:n-1]
	if len(restored) == 0 {
		return []string{"(工作区已是最新)"}, nil
	}
	return restored, nil
}

func (s *Store) Status(ctx context.Context) string {
	entries, err := s.List(ctx)
	if err != nil || len(entries) == 0 {
		return "没有检查点。模型修改文件后自动创建。"
	}
	recent := 0
	for _, e := range entries {
		if time.Since(e.When) < 5*time.Minute {
			recent++
		}
	}
	return fmt.Sprintf("%d 个检查点 (%d 个最近五分钟) — /rewind N 回滚", len(entries), recent)
}

// Diff returns the unified diff introduced by the last `steps` checkpoints
// (i.e. what the latest snapshot commit changed relative to its parent).
// Returns an empty string when there is no diff to show (no checkpoints yet,
// or an empty --allow-empty snapshot).
func (s *Store) Diff(ctx context.Context, steps int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if steps <= 0 {
		steps = 1
	}
	out, err := s.gitCmd(ctx, "diff", fmt.Sprintf("HEAD~%d", steps), "HEAD")
	if err != nil {
		return "", fmt.Errorf("checkpoint diff: %w", err)
	}
	return out, nil
}

// DiffBetween returns the combined diff between two snapshots (hash or any
// git revision) — the data source for /replay <a> <b> (OpenCode git-backed
// session review parity): compare any two points of a session's timeline.
func (s *Store) DiffBetween(ctx context.Context, from, to string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out, err := s.gitCmd(ctx, "diff", from, to)
	if err != nil {
		return "", fmt.Errorf("checkpoint diff %s..%s: %w", from, to, err)
	}
	return out, nil
}

func (s *Store) gitCmd(ctx context.Context, args ...string) (string, error) {
	cmdArgs := append([]string{"--git-dir", s.gitDir, "--work-tree", s.workDir}, args...)
	cmd := executil.CommandContext(ctx, "git", cmdArgs...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func sanitize(id string) string {
	id = strings.ReplaceAll(id, "/", "_")
	id = strings.ReplaceAll(id, "\\", "_")
	id = strings.ReplaceAll(id, "..", "_")
	return id
}

func parseUnix(s string) int64 {
	var n int64
	fmt.Sscanf(s, "%d", &n)
	return n
}

var DefaultStores sync.Map

func GetOrOpen(sessionID string) (*Store, error) {
	if v, ok := DefaultStores.Load(sessionID); ok {
		return v.(*Store), nil
	}
	s, err := Open(sessionID)
	if err != nil {
		return nil, err
	}
	DefaultStores.Store(sessionID, s)
	return s, nil
}
