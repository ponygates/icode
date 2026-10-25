package tool

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/executil"
	"github.com/ponygates/icode/internal/types"
)

// ============================================================================
// GitTool — git diff/commit/status/log/branch
// ============================================================================

// gitHardening are "-c" overrides applied to every model-invoked git command.
//
// Why this exists: a repository can carry its own configuration, and the model
// can write files. Without these overrides a plain `git status` is enough to
// execute an arbitrary program, because git honours, from the repository:
//
//   - core.fsmonitor   → a binary git runs on every status query
//   - core.pager       → a program git pipes output through
//   - diff.external    → a program git forks for diffs
//   - core.hooksPath   → a directory of scripts git runs on commit/checkout
//   - protocol.ext.allow → lets a remote use the `ext::` transport (shell)
//
// None of these are needed for the operations we expose, so we pin them off.
// The remaining known gap is filter drivers (filter.<name>.clean from
// .gitattributes): git has no global switch for those, so repository-config
// trust is still a real boundary — see the note in docs/sandbox.md.
var gitHardening = []string{
	"-c", "core.fsmonitor=false",
	"-c", "core.pager=cat",
	"-c", "diff.external=",
	"-c", "protocol.ext.allow=never",
	"-c", "submodule.recurse=false",
}

// gitNoHooksPath returns a path that does not exist and is not created by us,
// so `core.hooksPath` points at "no hooks" rather than at a directory the
// model could populate. Git does not require the directory to exist.
func gitNoHooksPath() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf(".icode-nohooks-%d", os.Getpid()))
}

// newGitCmd builds a git command that runs in this call's execution scope
// (the sub-agent's worktree when isolated) with the repository's executable
// configuration disabled.
func newGitCmd(ctx context.Context, args ...string) *exec.Cmd {
	full := make([]string, 0, len(gitHardening)+2+len(args))
	full = append(full, gitHardening...)
	full = append(full, "-c", "core.hooksPath="+gitNoHooksPath())
	full = append(full, args...)
	cmd := executil.CommandContext(ctx, "git", full...)
	// Empty Dir inherits the process directory, which is the pre-existing
	// behaviour for main-agent calls. Sub-agents get their worktree here —
	// without this, an "isolated" agent ran its writes in the worktree but
	// its git commands still hit the user's checkout.
	cmd.Dir = ProjectDirFromContext(ctx)
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"GIT_EDITOR=true",
		"GIT_PAGER=cat",
		"GIT_OPTIONAL_LOCKS=0",
	)
	return cmd
}

// gitRepoRoot describes where the command ran, so a confusing "not a git
// repository" error points at the actual directory instead of the process cwd.
func gitRepoRoot(ctx context.Context) string {
	if root := ProjectDirFromContext(ctx); root != "" {
		return root
	}
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return wd
}

type GitDiffTool struct{}

func (t *GitDiffTool) Def() types.ToolDef {
	return types.ToolDef{
		Name:        "git_diff",
		Description: "Show git diff for staged or unstaged changes.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"staged": map[string]any{
					"type":        "boolean",
					"description": "If true, show staged (cached) changes. Default: false.",
				},
			},
		},
	}
}

func (t *GitDiffTool) Execute(ctx context.Context, args string) (*types.ToolResult, error) {
	staged, _ := parseBoolArg(args, "staged")

	cmdArgs := []string{"diff"}
	if staged {
		cmdArgs = append(cmdArgs, "--cached")
	}

	ctx2, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := newGitCmd(ctx2, cmdArgs...)
	output, err := cmd.CombinedOutput()
	if err != nil && len(output) == 0 {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("git diff in %s: %v", gitRepoRoot(ctx), err),
		}, nil
	}

	return &types.ToolResult{Success: true, Content: string(output)}, nil
}

type GitCommitTool struct{}

func (t *GitCommitTool) Def() types.ToolDef {
	return types.ToolDef{
		Name:        "git_commit",
		Description: "Stage changes and commit with a message. By default stages ALL changes; pass 'files' to stage specific paths only. Repository hooks are skipped unless run_hooks is true.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"message": map[string]any{
					"type":        "string",
					"description": "Commit message",
				},
				"files": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "Optional: paths to stage and commit (relative to repo root). When omitted, all changes are staged.",
				},
				"run_hooks": map[string]any{
					"type":        "boolean",
					"description": "Run the repository's commit hooks. Default false: hooks are scripts from the working tree and execute outside this tool's control.",
				},
			},
			"required": []string{"message"},
		},
	}
}

func (t *GitCommitTool) Execute(ctx context.Context, args string) (*types.ToolResult, error) {
	msg, err := parseArg(args, "message")
	if err != nil {
		return nil, err
	}
	runHooks, _ := parseBoolArg(args, "run_hooks")

	ctx2, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// Stage specific files when given; otherwise stage everything. Selective
	// staging keeps unrelated work out of the commit (Claude Code parity).
	var addArgs []string
	if files := parseStringArrayArg(args, "files"); len(files) > 0 {
		addArgs = append(addArgs, files...)
	} else {
		addArgs = append(addArgs, "-A")
	}
	addCmd := newGitCmd(ctx2, append([]string{"add"}, addArgs...)...)
	if err := addCmd.Run(); err != nil {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("git add in %s: %v", gitRepoRoot(ctx), err),
		}, nil
	}

	commitArgs := []string{"commit", "-m", msg}
	if !runHooks {
		// --no-verify covers pre-commit/commit-msg even when a hooks path is
		// restored by some other config source; the -c override above covers
		// the rest.
		commitArgs = append(commitArgs, "--no-verify")
	}
	commitCmd := newGitCmd(ctx2, commitArgs...)
	output, err := commitCmd.CombinedOutput()
	if err != nil {
		return &types.ToolResult{Success: false, Error: fmt.Sprintf("git commit: %v\n%s", err, string(output))}, nil
	}

	content := string(output)
	if !runHooks {
		content += "\n(hooks skipped: pass run_hooks=true to run the repository's commit hooks)"
	}
	return &types.ToolResult{Success: true, Content: content}, nil
}

type GitStatusTool struct{}

func (t *GitStatusTool) Def() types.ToolDef {
	return types.ToolDef{
		Name:        "git_status",
		Description: "Show git status (modified, staged, untracked files).",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	}
}

func (t *GitStatusTool) Execute(ctx context.Context, args string) (*types.ToolResult, error) {
	ctx2, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := newGitCmd(ctx2, "status", "--short", "--branch")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("git status in %s: %v", gitRepoRoot(ctx), err),
		}, nil
	}

	return &types.ToolResult{Success: true, Content: string(output)}, nil
}

type GitLogTool struct{}

func (t *GitLogTool) Def() types.ToolDef {
	return types.ToolDef{
		Name:        "git_log",
		Description: "Show recent commit history (hash, date, message).",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"n": map[string]any{
					"type":        "integer",
					"description": "Number of commits to show. Default: 20.",
				},
			},
		},
	}
}

func (t *GitLogTool) Execute(ctx context.Context, args string) (*types.ToolResult, error) {
	n := 20
	if nStr, err := parseArg(args, "n"); err == nil {
		if v, convErr := strconv.Atoi(strings.TrimSpace(nStr)); convErr == nil && v > 0 && v <= 200 {
			n = v
		}
	}

	ctx2, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := newGitCmd(ctx2, "log",
		"--pretty=format:%h %ad %s", "--date=short", "-n", strconv.Itoa(n))
	output, err := cmd.CombinedOutput()
	if err != nil {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("git log in %s: %v", gitRepoRoot(ctx), err),
		}, nil
	}

	return &types.ToolResult{Success: true, Content: string(output)}, nil
}

type GitBranchTool struct{}

func (t *GitBranchTool) Def() types.ToolDef {
	return types.ToolDef{
		Name:        "git_branch",
		Description: "List local/remote branches (current marked with *), or switch to an existing branch by name.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"branch": map[string]any{
					"type":        "string",
					"description": "Branch name to switch to. Omit to list branches.",
				},
			},
		},
	}
}

func (t *GitBranchTool) Execute(ctx context.Context, args string) (*types.ToolResult, error) {
	branch, _ := parseArg(args, "branch")

	ctx2, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if branch != "" {
		cmd := newGitCmd(ctx2, "checkout", branch)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return &types.ToolResult{Success: false, Error: fmt.Sprintf("git checkout: %v\n%s", err, string(output))}, nil
		}
		return &types.ToolResult{Success: true, Content: string(output)}, nil
	}

	cmd := newGitCmd(ctx2, "branch", "-a", "-vv")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("git branch in %s: %v", gitRepoRoot(ctx), err),
		}, nil
	}

	return &types.ToolResult{Success: true, Content: string(output)}, nil
}
