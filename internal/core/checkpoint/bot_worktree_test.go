package checkpoint

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=iCode Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=iCode Test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "init")
	return dir
}

// TestCreateNamedWorktreeUsesGivenBranch：具名 worktree 建在指定分支上，
// 基于当前 HEAD。
func TestCreateNamedWorktreeUsesGivenBranch(t *testing.T) {
	repo := newRepo(t)
	wt, err := CreateNamedWorktree(repo, BotBranchPrefix+"coder-1")
	if err != nil {
		t.Fatalf("CreateNamedWorktree: %v", err)
	}
	defer func() { _ = wt.Discard() }()
	if wt.Branch != BotBranchPrefix+"coder-1" {
		t.Fatalf("branch = %q", wt.Branch)
	}
	if got := runGit(t, wt.Dir, "rev-parse", "--abbrev-ref", "HEAD"); got != wt.Branch {
		t.Fatalf("checked-out branch = %q, want %q", got, wt.Branch)
	}
	if got := runGit(t, wt.Dir, "rev-parse", "HEAD"); got != wt.BaseRef {
		t.Fatalf("worktree HEAD %s != base %s", got, wt.BaseRef)
	}
}

// TestReleaseKeepsBranch：Release 只撤检出、留分支——常驻 coder 停下来时
// 的收尾动作，成果必须留在分支上等人 cherry-pick。
func TestReleaseKeepsBranch(t *testing.T) {
	repo := newRepo(t)
	wt, err := CreateNamedWorktree(repo, BotBranchPrefix+"coder-keep")
	if err != nil {
		t.Fatalf("CreateNamedWorktree: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wt.Dir, "feature.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := wt.Commit("resident bot work"); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if err := wt.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, err := os.Stat(wt.Dir); !os.IsNotExist(err) {
		t.Fatalf("checkout dir still exists after Release: %v", err)
	}
	if !strings.Contains(runGit(t, repo, "branch", "--list", wt.Branch), wt.Branch) {
		t.Fatal("Release deleted the branch; it must keep it")
	}
	if !strings.Contains(runGit(t, repo, "show", wt.Branch+":feature.txt"), "work") {
		t.Fatal("committed work missing from the kept branch")
	}
}

// TestPreserveBotWorktreesCommitsAndKeeps：上个进程遗留的 bot 工作区：
// 未提交的改动先提交再撤检出，分支保留；普通 icode/wt-* 不受影响。
func TestPreserveBotWorktreesCommitsAndKeeps(t *testing.T) {
	repo := newRepo(t)
	stale, err := CreateNamedWorktree(repo, BotBranchPrefix+"coder-stale")
	if err != nil {
		t.Fatalf("CreateNamedWorktree: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stale.Dir, "half-done.txt"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clean, err := CreateNamedWorktree(repo, BotBranchPrefix+"reviewer-clean")
	if err != nil {
		t.Fatalf("CreateNamedWorktree: %v", err)
	}
	_ = clean // 无改动：提交数为 0，检出照样撤掉。

	if n := PreserveBotWorktrees(repo); n != 1 {
		t.Fatalf("PreserveBotWorktrees = %d branches with work, want 1", n)
	}
	for _, d := range []string{stale.Dir, clean.Dir} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("stale checkout %s not removed: %v", d, err)
		}
	}
	if !strings.Contains(runGit(t, repo, "show", stale.Branch+":half-done.txt"), "uncommitted") {
		t.Fatal("uncommitted bot work was lost instead of being committed to its branch")
	}
	for _, b := range []string{stale.Branch, clean.Branch} {
		if !strings.Contains(runGit(t, repo, "branch", "--list", b), b) {
			t.Fatalf("branch %s was deleted; Preserve must never delete", b)
		}
	}
	if got := runGit(t, repo, "worktree", "list"); strings.Count(got, "\n") != 0 {
		t.Fatalf("worktree registry not back to the main checkout:\n%s", got)
	}

	// 非 git 目录：安静地什么都不做。
	if n := PreserveBotWorktrees(t.TempDir()); n != 0 {
		t.Fatalf("outside a repo = %d, want 0", n)
	}
}

// TestHasBotWorktreesScansTemp：廉价的「有没有遗留」探针——只扫临时目录，
// 一次 git 都不起（老机器上三次 git 调用近一秒，启动路径上付不起）。
func TestHasBotWorktreesScansTemp(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)

	if hasBotWorktrees() {
		t.Fatal("empty temp dir reported a leftover bot checkout")
	}
	leftover := filepath.Join(dir, botWorktreeDirPrefix+"123")
	if err := os.MkdirAll(leftover, 0o755); err != nil {
		t.Fatal(err)
	}
	if !hasBotWorktrees() {
		t.Fatal("leftover bot checkout not detected")
	}
	if err := os.RemoveAll(leftover); err != nil {
		t.Fatal(err)
	}
	// 同前缀的文件不是 worktree，不能当成有遗留。
	if err := os.WriteFile(filepath.Join(dir, botWorktreeDirPrefix+"file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if hasBotWorktrees() {
		t.Fatal("a file carrying the prefix must not count as a checkout")
	}
}
