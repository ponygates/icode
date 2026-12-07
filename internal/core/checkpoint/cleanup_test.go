package checkpoint

import "testing"

// TestCleanupWorktreesRemovesOnlyTransientBranches：清理只认 icode/wt-*，bot 的
// icode/ibot-* 分支是跨会话的工作成果，必须原样保留——这是「接线 CleanupWorktrees」
// 唯一可能伤到人的地方。
func TestCleanupWorktreesRemovesOnlyTransientBranches(t *testing.T) {
	repo := newRepo(t)

	// 崩溃会话留下的临时检查点（时间戳命名）。
	runGit(t, repo, "branch", "icode/wt-1700000000000000000")
	runGit(t, repo, "branch", "icode/wt-1700000000000000001")
	// 常驻 bot 的工作分支。
	runGit(t, repo, "branch", "icode/ibot-coder-1700000000000000002")
	// 用户自己的分支。
	runGit(t, repo, "branch", "feature/mine")

	CleanupWorktrees(repo)

	if out := runGit(t, repo, "branch", "--list", "icode/wt-*"); out != "" {
		t.Fatalf("transient worktree branches survived: %q", out)
	}
	for _, keep := range []string{"icode/ibot-coder-1700000000000000002", "feature/mine"} {
		if out := runGit(t, repo, "branch", "--list", keep); out == "" {
			t.Fatalf("branch %q was deleted by the cleanup", keep)
		}
	}
}

// TestCleanupWorktreesIgnoresNonRepo：不在仓库里时安静返回，不 panic、不报错。
func TestCleanupWorktreesIgnoresNonRepo(t *testing.T) {
	CleanupWorktrees(t.TempDir())
}
