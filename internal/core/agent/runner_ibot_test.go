package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ponygates/icode/internal/core/permission"
	"github.com/ponygates/icode/internal/core/tool"
	"github.com/ponygates/icode/internal/types"
)

// These tests pin the three runner hooks a resident iBot relies on: a
// caller-owned working directory, an approval channel for gate "asks", and a
// one-shot worktree that cleans up after exporting its patch.

// writeCall builds a write_file tool call with a JSON-safe Windows path.
func writeCall(id, path, content string) types.StreamEvent {
	raw, err := json.Marshal(map[string]string{"path": path, "content": content})
	if err != nil {
		panic(err)
	}
	return types.StreamEvent{Type: types.EventToolUse, ToolCall: &types.LiveToolCall{
		ID: id, Name: "write_file", Arguments: string(raw),
	}}
}

// TestPinnedWorkDirIsHonouredWithoutWorktree：调用方给了目录就在那里
// 执行——既不建 worktree，也不碰项目根。
func TestPinnedWorkDirIsHonouredWithoutWorktree(t *testing.T) {
	repo := newTestRepo(t)
	tools := tool.NewRegistry()
	tools.Register(&tool.WriteFileTool{})
	pinned := filepath.Join(t.TempDir(), "coder-wt")
	if err := os.MkdirAll(pinned, 0o755); err != nil {
		t.Fatal(err)
	}
	provider := &scriptedProvider{steps: [][]types.StreamEvent{{
		writeCall("call-1", "note.txt", "from the bot\n"),
		{Type: types.EventDone},
	}, {
		{Type: types.EventText, Content: "wrote it"},
		{Type: types.EventDone},
	}}}
	r := NewRunnerWithGate(&stubRegistry{provider: provider, model: testModel()}, tools, permission.NewGate(permission.ModeYOLO))
	r.SetProjectDir(repo)
	def := &AgentDef{Name: "coder", Model: "test-model", Tools: []string{"write_file"}, MaxTokens: 256, MaxRounds: 2}

	ctx := WithWorkDir(context.Background(), pinned)
	out, _, err := r.Run(ctx, def, "write a note")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.Contains(out, "worktree-patch") {
		t.Fatalf("a pinned dir must not finalise a worktree patch:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(pinned, "note.txt")); err != nil {
		t.Fatalf("file not written into the pinned dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "note.txt")); !os.IsNotExist(err) {
		t.Fatalf("the project root was written to: %v", err)
	}
	if out := gitLines(t, repo, "worktree", "list"); len(out) != 1 {
		t.Fatalf("a worktree was created for a pinned run: %v", out)
	}
}

// TestInteractiveApprovalResolvesGateAsks：门禁说"需确认"时，普通子代理
// 照旧硬拒；带可审批标记的 run 走宿主处理器，批准即放行，allow_all
// 之后同一会话不再问。
func TestInteractiveApprovalResolvesGateAsks(t *testing.T) {
	tools := tool.NewRegistry()
	tools.Register(&tool.WriteFileTool{})
	gate := permission.NewGate(permission.ModeAuto)
	// 前提：auto 模式下写文件必须是要确认的，否则这个测试什么也没测。
	if d := gate.Check("pre", permission.Action{Tool: "write_file"}).Decision; d != permission.DecisionAsk {
		t.Fatalf("precondition: write_file in auto mode = %v, want ask", d)
	}
	dir := t.TempDir()
	twoWrites := [][]types.StreamEvent{{
		writeCall("call-1", filepath.Join(dir, "a.txt"), "a"),
		writeCall("call-2", filepath.Join(dir, "b.txt"), "b"),
		{Type: types.EventDone},
	}, {
		{Type: types.EventText, Content: "done"},
		{Type: types.EventDone},
	}}
	def := func() *AgentDef {
		return &AgentDef{Name: "coder", Model: "test-model", Tools: []string{"write_file"}, MaxTokens: 256, MaxRounds: 2}
	}

	// 1) 不可审批的 run：硬拒，文件不存在，模型拿到明确的拒绝原因。
	provider := &scriptedProvider{steps: twoWrites}
	r := NewRunnerWithGate(&stubRegistry{provider: provider, model: testModel()}, tools, gate)
	if _, _, err := r.Run(tool.WithSessionID(context.Background(), "ibot:plain"), def(), "write"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("non-interactive run wrote the file: %v", err)
	}
	// 被拒的调用必须留在上下文里（旧实现会被 snip 删掉，模型看不到任何
	// 反馈，只会原样重试到被守卫掐掉）。
	if !toolResultMentions(provider, "call-1", "Permission denied") {
		t.Fatal("non-interactive deny text not delivered to the model")
	}
	// 两次写都被拒：user + assistant(2 个调用) + 2 条结果。
	if n := len(provider.requests[1].Messages); n != 4 {
		t.Fatalf("follow-up request has %d messages, want 4 (user + refused call + 2 results)", n)
	}

	// 2) 可审批 + 批准：放行。
	provider2 := &scriptedProvider{steps: twoWrites}
	var asks int32
	r2 := NewRunnerWithGate(&stubRegistry{provider: provider2, model: testModel()}, tools, gate)
	r2.SetAskHandler(func(ctx context.Context, sessionID string, act permission.Action, res permission.CheckResult) permission.Decision {
		atomic.AddInt32(&asks, 1)
		if sessionID != "ibot:allowed" || act.Tool != "write_file" {
			t.Errorf("handler got session=%q action=%+v", sessionID, act)
		}
		return permission.DecisionAllow
	})
	ctx := WithInteractiveApproval(tool.WithSessionID(context.Background(), "ibot:allowed"))
	if _, _, err := r2.Run(ctx, def(), "write"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); err != nil {
		t.Fatalf("approved write did not land: %v", err)
	}
	// 只批准了这一次：第二个写仍要再问。
	if got := atomic.LoadInt32(&asks); got != 2 {
		t.Fatalf("handler called %d times, want 2（allow 只放行一次）", got)
	}

	// 3) allow_all：本会话之后不再问。
	for _, f := range []string{"a.txt", "b.txt"} {
		_ = os.Remove(filepath.Join(dir, f))
	}
	provider3 := &scriptedProvider{steps: twoWrites}
	var asks3 int32
	r3 := NewRunnerWithGate(&stubRegistry{provider: provider3, model: testModel()}, tools, gate)
	r3.SetAskHandler(func(context.Context, string, permission.Action, permission.CheckResult) permission.Decision {
		atomic.AddInt32(&asks3, 1)
		return permission.DecisionAllowAll
	})
	if _, _, err := r3.Run(WithInteractiveApproval(tool.WithSessionID(context.Background(), "ibot:forever")), def(), "write"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := atomic.LoadInt32(&asks3); got != 1 {
		t.Fatalf("handler called %d times after allow_all, want 1", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "b.txt")); err != nil {
		t.Fatalf("second write after allow_all did not land: %v", err)
	}
}

// TestIsolatedRunReleasesItsWorktree：一次性隔离 run 导出 patch 后必须
// 撤掉 worktree——以前每个有改动的 run 都在磁盘上留一份检出。
func TestIsolatedRunReleasesItsWorktree(t *testing.T) {
	repo := newTestRepo(t)
	tools := tool.NewRegistry()
	tools.Register(&tool.WriteFileTool{})
	provider := &scriptedProvider{steps: [][]types.StreamEvent{{
		writeCall("call-1", "generated.txt", "from the agent\n"),
		{Type: types.EventDone},
	}, {
		{Type: types.EventText, Content: "wrote it"},
		{Type: types.EventDone},
	}}}
	r := NewRunnerWithGate(&stubRegistry{provider: provider, model: testModel()}, tools, permission.NewGate(permission.ModeYOLO))
	r.SetProjectDir(repo)
	out, _, err := r.Run(context.Background(), &AgentDef{
		Name: "isolated", Model: "test-model", Isolation: "worktree", Tools: []string{"write_file"}, MaxTokens: 256, MaxRounds: 2,
	}, "create generated.txt")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, "generated.txt") {
		t.Fatalf("patch missing from output:\n%s", out)
	}
	if got := gitLines(t, repo, "worktree", "list"); len(got) != 1 {
		t.Fatalf("worktree left behind after the run: %v", got)
	}
	if got := gitLines(t, repo, "branch", "--list", "icode/wt-*"); len(got) != 0 {
		t.Fatalf("branch left behind after the run: %v", got)
	}
}

// toolResultMentions reports whether the tool_result for callID carries text.
func toolResultMentions(p *scriptedProvider, callID, text string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, req := range p.requests {
		for _, m := range req.Messages {
			if m.Role == types.RoleTool && m.ToolID == callID && strings.Contains(m.Content, text) {
				return true
			}
		}
	}
	return false
}

func gitLines(t *testing.T, dir string, args ...string) []string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// TestResidentContextAugmenter：常驻 bot 拿到宿主注入的项目/环境/技能/MCP
// 上下文；一次性子代理不拿——后者的价值就是窄上下文。执行目录也作为
// 显式参数传给渲染器，避免 bot 把进程 CWD 当成自己的 worktree。
func TestResidentContextAugmenter(t *testing.T) {
	provider := &scriptedProvider{steps: [][]types.StreamEvent{{
		{Type: types.EventText, Content: "ok"},
		{Type: types.EventDone},
	}}}
	r := NewRunner(&stubRegistry{provider: provider, model: testModel()}, tool.NewRegistry())
	var gotDir, gotBot string
	r.SetPromptAugmenter(func(dir, bot string) string {
		gotDir, gotBot = dir, bot
		return "## HOST CONTEXT\nresident-marker"
	})
	def := &AgentDef{Name: "coder", Model: "test-model", MaxTokens: 64, MaxRounds: 1}

	dir := t.TempDir()
	if _, _, err := r.Run(WithResidentContext(WithWorkDir(context.Background(), dir)), def, "go"); err != nil {
		t.Fatalf("resident run: %v", err)
	}
	if gotDir != dir {
		t.Fatalf("augmenter dir = %q, want %q", gotDir, dir)
	}
	if gotBot != "coder" {
		t.Fatalf("augmenter bot = %q, want %q", gotBot, "coder")
	}
	if !strings.Contains(provider.requests[0].SystemPrompt, "resident-marker") {
		t.Fatalf("resident prompt missing host context:\n%s", provider.requests[0].SystemPrompt)
	}

	// A normal sub-agent run must stay untouched.
	provider2 := &scriptedProvider{steps: [][]types.StreamEvent{{
		{Type: types.EventText, Content: "ok"},
		{Type: types.EventDone},
	}}}
	r2 := NewRunner(&stubRegistry{provider: provider2, model: testModel()}, tool.NewRegistry())
	r2.SetPromptAugmenter(func(string, string) string { return "resident-marker" })
	if _, _, err := r2.Run(context.Background(), def, "go"); err != nil {
		t.Fatalf("plain run: %v", err)
	}
	if strings.Contains(provider2.requests[0].SystemPrompt, "resident-marker") {
		t.Fatal("one-shot sub-agent received resident-only context")
	}
}
