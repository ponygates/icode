// Worktree isolation — Claude Code parity. A sub-agent flagged
// isolation:"worktree" runs against a temporary git worktree (an independent
// checkout on its own branch), so its edits and shell commands can never
// touch the user's checkout. If the agent changed nothing the worktree is
// discarded automatically; otherwise a patch is surfaced to the caller, which
// decides whether to apply it.
package checkpoint

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"

	executil "github.com/ponygates/icode/internal/executil"
)

// Worktree is one isolated checkout of a repository.
type Worktree struct {
	RepoDir string // the user's original repository
	Dir     string // temporary worktree path
	Branch  string // dedicated branch created for this worktree
	BaseRef string // ref the branch started from
}

// gitOut runs a git command in dir and returns trimmed stdout.
func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := executil.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		msg := ""
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		return "", fmt.Errorf("git %s: %v %s", strings.Join(args, " "), err, msg)
	}
	return strings.TrimSpace(string(out)), nil
}

// CreateWorktree adds a temporary worktree for repoDir on a fresh branch.
// repoDir must be inside a git repository; the current HEAD is used as the
// base ref.
func CreateWorktree(repoDir string) (*Worktree, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	top, err := gitOut(ctx, repoDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	base, err := gitOut(ctx, top, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("resolve HEAD: %w", err)
	}

	tmp, err := os.MkdirTemp("", "icode-wt-")
	if err != nil {
		return nil, err
	}
	branch := fmt.Sprintf("icode/wt-%d", time.Now().UnixNano())
	if _, err := gitOut(ctx, top, "worktree", "add", tmp, "-b", branch); err != nil {
		_ = os.RemoveAll(tmp)
		return nil, err
	}
	return &Worktree{RepoDir: top, Dir: tmp, Branch: branch, BaseRef: base}, nil
}

// BotBranchPrefix is the branch namespace of resident iBot worktrees
// (icode/ibot-<name>-<ts>). It deliberately does not match CleanupWorktrees'
// "icode/wt-*" pattern: a resident coder's work must survive a restart when
// it was committed for the user, and stale ones are handled by
// PreserveBotWorktrees instead.
const BotBranchPrefix = "icode/ibot-"

// botWorktreeDirPrefix is the temp-dir prefix CreateNamedWorktree uses for
// resident-bot checkouts. It doubles as the cheap "anything to preserve?"
// probe in PreserveBotWorktrees.
const botWorktreeDirPrefix = "icode-ibot-wt-"

// hasBotWorktrees reports whether the temp dir holds at least one bot
// checkout. Deliberately a directory scan, not a git query.
func hasBotWorktrees() bool {
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		return false
	}
	for _, ent := range entries {
		if ent.IsDir() && strings.HasPrefix(ent.Name(), botWorktreeDirPrefix) {
			return true
		}
	}
	return false
}

// CreateNamedWorktree adds a temporary worktree for repoDir on the named
// branch. The branch must not exist or be checked out anywhere — callers
// generate a unique name (timestamp suffix) so every process gets a fresh
// checkout off HEAD while earlier branches stay available for cherry-pick.
func CreateNamedWorktree(repoDir, branch string) (*Worktree, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	top, err := gitOut(ctx, repoDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	base, err := gitOut(ctx, top, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("resolve HEAD: %w", err)
	}
	tmp, err := os.MkdirTemp("", botWorktreeDirPrefix)
	if err != nil {
		return nil, err
	}
	if _, err := gitOut(ctx, top, "worktree", "add", tmp, "-b", branch); err != nil {
		_ = os.RemoveAll(tmp)
		return nil, err
	}
	return &Worktree{RepoDir: top, Dir: tmp, Branch: branch, BaseRef: base}, nil
}

// Release removes the worktree checkout but keeps its branch. Use it when the
// branch carries commits the user should still be able to cherry-pick —
// Discard would delete the branch along with the checkout.
func (w *Worktree) Release() error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := gitOut(ctx, w.RepoDir, "worktree", "remove", "--force", w.Dir); err != nil {
		_ = os.RemoveAll(w.Dir) // best-effort fallback
		return err
	}
	return nil
}

// HasChanges reports whether any file differs from the worktree's starting
// point (staged, unstaged, or untracked).
func (w *Worktree) HasChanges() bool {
	out, err := gitOut(context.Background(), w.Dir, "status", "--porcelain")
	return err == nil && out != ""
}

// Diff returns the unified diff of all changes in the worktree relative to
// its base commit, including untracked files staged for visibility.
func (w *Worktree) Diff() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Stage everything so untracked files appear in `diff --cached`.
	if _, err := gitOut(ctx, w.Dir, "add", "-A"); err != nil {
		return "", err
	}
	return gitOut(ctx, w.Dir, "diff", "--cached", w.BaseRef)
}

// Commit records all worktree changes on the isolation branch.
func (w *Worktree) Commit(message string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if message == "" {
		message = "iCode worktree changes"
	}
	if _, err := gitOut(ctx, w.Dir, "add", "-A"); err != nil {
		return err
	}
	_, err := gitOut(ctx, w.Dir, "commit", "-m", message,
		"--author=iCode <icode@local>", "-q")
	return err
}

// Discard removes the worktree directory and deletes its branch. Safe to
// call twice; uncommitted changes are destroyed by design ("no changes → no
// trace" semantics).
func (w *Worktree) Discard() error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var firstErr error
	if _, err := gitOut(ctx, w.RepoDir, "worktree", "remove", "--force", w.Dir); err != nil {
		firstErr = err
		_ = os.RemoveAll(w.Dir) // best-effort fallback
	}
	if _, berr := gitOut(ctx, w.RepoDir, "branch", "-D", w.Branch); berr != nil {
		log.Printf("[checkpoint] discard: delete worktree branch %s failed: %v", w.Branch, berr)
	}
	return firstErr
}

// PreserveBotWorktrees tidies resident-bot worktrees left by a previous
// process (crash, kill, window close without Stop). Uncommitted changes are
// committed on the spot so nothing a bot did is lost; then the checkout is
// removed and the branch kept. Returns the number of branches preserved.
//
// Unlike CleanupWorktrees it never deletes a branch: "icode/ibot-*" is where
// a coder's finished-but-unapplied work waits for the user.
func PreserveBotWorktrees(repoDir string) int {
	// Cheap gate first: resident-bot checkouts live under os.TempDir(), so a
	// plain directory scan answers "is there anything to do?" in ~1ms. The
	// git calls below cost the better part of a second on a slow disk, and on
	// a normal startup there is nothing to preserve — paying that at every
	// launch just to find out is not worth it. (A worktree whose directory was
	// deleted by hand is therefore left for `git worktree prune` to clean up
	// later; it has no files to lose.)
	if !hasBotWorktrees() {
		return 0
	}
	top, err := gitOut(context.Background(), repoDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, perr := gitOut(ctx, top, "worktree", "prune", "--expire", "now"); perr != nil {
		log.Printf("[checkpoint] bot worktree prune failed: %v", perr)
	}
	out, err := gitOut(ctx, top, "worktree", "list", "--porcelain")
	if err != nil {
		return 0
	}
	kept := 0
	var dir, branch string
	flush := func() {
		if dir == "" || !strings.HasPrefix(branch, "refs/heads/"+BotBranchPrefix) {
			return
		}
		wt := &Worktree{RepoDir: top, Dir: dir, Branch: strings.TrimPrefix(branch, "refs/heads/")}
		if wt.HasChanges() {
			if err := wt.Commit("iCode resident bot run (preserved on restart)"); err != nil {
				log.Printf("[checkpoint] preserve %s: commit failed, checkout kept: %v", wt.Branch, err)
				return
			}
			kept++
		}
		if err := wt.Release(); err != nil {
			log.Printf("[checkpoint] release %s: %v", wt.Branch, err)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			dir, branch = strings.TrimSpace(line[len("worktree "):]), ""
		case strings.HasPrefix(line, "branch "):
			branch = strings.TrimSpace(line[len("branch "):])
		}
	}
	flush()
	return kept
}

// CleanupWorktrees prunes stale iCode worktrees/branches left behind by
// crashed sessions. Called at app bootstrap.
func CleanupWorktrees(repoDir string) {
	top, err := gitOut(context.Background(), repoDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, perr := gitOut(ctx, top, "worktree", "prune"); perr != nil {
		log.Printf("[checkpoint] worktree prune at bootstrap failed: %v", perr)
	}
	branches, err := gitOut(ctx, top, "branch", "--list", "icode/wt-*")
	if err != nil || branches == "" {
		return
	}
	failed := 0
	for _, b := range strings.Split(branches, "\n") {
		b = strings.TrimPrefix(strings.TrimSpace(b), "* ")
		if b == "" {
			continue
		}
		if _, derr := gitOut(ctx, top, "branch", "-D", b); derr != nil {
			failed++
		}
	}
	if failed > 0 {
		log.Printf("[checkpoint] bootstrap worktree cleanup: failed to delete %d stale branch(es)", failed)
	}
}
