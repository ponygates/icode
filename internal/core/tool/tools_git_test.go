package tool

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=iCode Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=iCode Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func newGitRepo(t *testing.T) string {
	t.Helper()
	requireGit(t)
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-q", "-m", "init")
	return dir
}

// A sub-agent running in a worktree must see the worktree's state. Before the
// execution root was threaded through context, these tools silently reported
// on the user's checkout instead.
func TestGitToolsFollowExecutionRoot(t *testing.T) {
	repo := newGitRepo(t)

	wtDir := filepath.Join(t.TempDir(), "wt")
	gitRun(t, repo, "worktree", "add", "-q", wtDir, "-b", "icode/test-branch")

	// Change something inside the worktree only.
	if err := os.WriteFile(filepath.Join(wtDir, "only-in-worktree.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := WithProjectDir(context.Background(), wtDir)
	res, err := (&GitStatusTool{}).Execute(ctx, `{}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !res.Success {
		t.Fatalf("git_status failed: %s", res.Error)
	}
	if !strings.Contains(res.Content, "only-in-worktree.txt") {
		t.Fatalf("status did not report the worktree file:\n%s", res.Content)
	}
	if !strings.Contains(res.Content, "icode/test-branch") {
		t.Fatalf("status reported the wrong branch:\n%s", res.Content)
	}

	// The user's checkout must remain clean.
	plain, err := (&GitStatusTool{}).Execute(context.Background(), `{}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_ = plain
	repoStatus := gitRun(t, repo, "status", "--porcelain")
	if strings.Contains(repoStatus, "only-in-worktree.txt") {
		t.Fatalf("worktree change leaked into the main checkout:\n%s", repoStatus)
	}
}

// git_commit must not run repository hooks by default: a hook is a script from
// the working tree, and the model can write it.
func TestGitCommitSkipsHooksByDefault(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Git for Windows needs a POSIX shell to run the hook; skip rather than
		// assert on an environment we cannot guarantee.
		t.Skip("hook execution depends on the host shell")
	}
	repo := newGitRepo(t)

	marker := filepath.Join(t.TempDir(), "hook-ran")
	hooksDir := filepath.Join(repo, ".git", "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hook := "#!/bin/sh\ntouch " + marker + "\n"
	if err := os.WriteFile(filepath.Join(hooksDir, "pre-commit"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(repo, "change.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := WithProjectDir(context.Background(), repo)
	res, err := (&GitCommitTool{}).Execute(ctx, `{"message":"no hooks"}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !res.Success {
		t.Fatalf("commit failed: %s", res.Error)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatal("pre-commit hook ran despite hooks being skipped by default")
	}
	if !strings.Contains(res.Content, "hooks skipped") {
		t.Fatalf("result did not disclose the skipped hooks: %q", res.Content)
	}
}

// A repository's own config must not be able to turn a read-only git command
// into arbitrary code execution.
func TestGitCommandsNeutraliseExecutableConfig(t *testing.T) {
	args := strings.Join(gitHardening, " ")
	for _, want := range []string{"core.fsmonitor=false", "core.pager=cat", "diff.external=", "protocol.ext.allow=never"} {
		if !strings.Contains(args, want) {
			t.Errorf("hardening is missing %q (have: %s)", want, args)
		}
	}
	if strings.TrimSpace(gitNoHooksPath()) == "" {
		t.Fatal("hooks path override is empty")
	}
	// The override must point at a path we never create, so the model cannot
	// populate it and get a script executed on commit.
	if _, statErr := os.Stat(gitNoHooksPath()); !os.IsNotExist(statErr) {
		t.Fatalf("hooks path override points at an existing path: %s", gitNoHooksPath())
	}
}
