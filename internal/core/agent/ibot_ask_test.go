package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/core/tool"
	"github.com/ponygates/icode/internal/types"
)

// TestQuestionLoopAnswerAndStatus：提问挂起 → 快照与状态可见 → 越界/未知 id
// 被拒 → 回答放行 → 阻塞的 AskUser 拿到 0 基下标并清场。
func TestQuestionLoopAnswerAndStatus(t *testing.T) {
	m := NewBotManager(newBotScriptRunner())
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "coder"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	defer m.StopAll()
	m.SetQuestionWait(-1) // 一直等：这条用例只验回答路径，不让默认 30 分钟掺进来

	type answer struct {
		idx int
		err error
	}
	got := make(chan answer, 1)
	go func() {
		idx, err := m.AskUser(context.Background(), "coder", "用哪个目录？", []string{"src", "test", "   ", ""})
		got <- answer{idx, err}
	}()

	waitFor(t, "question shows up", func() bool { return len(m.PendingQuestions()) == 1 })
	q := m.PendingQuestions()[0]
	if q.Bot != "coder" || q.Question != "用哪个目录？" {
		t.Fatalf("pending snapshot: %+v", q)
	}
	if len(q.Options) != 2 || q.Options[0] != "src" || q.Options[1] != "test" {
		t.Fatalf("options = %v, want [src test]（空选项必须被丢掉）", q.Options)
	}
	if st := m.Status()[0]; st.Questions != 1 {
		t.Fatalf("status.Questions = %d, want 1", st.Questions)
	}

	// 越界与未知 id 都必须报错，且不能让挂起的提问被"回答掉"。
	if err := m.AnswerQuestion(q.ID, 5); err == nil || !strings.Contains(err.Error(), "超出范围") {
		t.Fatalf("out-of-range answer err = %v, want 超出范围", err)
	}
	if err := m.AnswerQuestion("botq-does-not-exist", 0); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown id err = %v, want not found", err)
	}
	if len(m.PendingQuestions()) != 1 {
		t.Fatal("a rejected answer must not clear the pending question")
	}

	if err := m.AnswerQuestion(q.ID, 1); err != nil {
		t.Fatalf("answer: %v", err)
	}
	select {
	case a := <-got:
		if a.err != nil || a.idx != 1 {
			t.Fatalf("AskUser = (%d, %v), want (1, nil)", a.idx, a.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("AskUser did not return after the answer")
	}
	waitFor(t, "question cleared", func() bool { return len(m.PendingQuestions()) == 0 })
}

// TestQuestionLoopTimeoutAndCancel：没人回答时按超时收场（-1 + 原因），
// 本轮被取消时同样收场并清场——bot 不会挂着问题空等。
func TestQuestionLoopTimeoutAndCancel(t *testing.T) {
	m := NewBotManager(newBotScriptRunner())
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "coder"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	defer m.StopAll()

	m.SetQuestionWait(120 * time.Millisecond)
	idx, err := m.AskUser(context.Background(), "coder", "走哪条路？", []string{"A", "B"})
	if idx != -1 || err == nil {
		t.Fatalf("AskUser = (%d, %v), want (-1, timeout error)", idx, err)
	}
	if !strings.Contains(err.Error(), "超时") {
		t.Fatalf("timeout err = %v, want 超时", err)
	}
	if len(m.PendingQuestions()) != 0 {
		t.Fatal("a timed-out question must be removed from the queue")
	}

	m.SetQuestionWait(-1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := m.AskUser(ctx, "coder", "继续吗？", []string{"继续", "停"})
		done <- err
	}()
	waitFor(t, "question shows up", func() bool { return len(m.PendingQuestions()) == 1 })
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled round must return an error, not an answer")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("AskUser did not return after cancel")
	}
	waitFor(t, "question cleared", func() bool { return len(m.PendingQuestions()) == 0 })
}

// TestQuestionLoopRejectsBadInput：不接受未注册 bot、空问题、空选项；
// 选项超过 9 个时截断（与 tool.AskUserTool 的上限一致）。
func TestQuestionLoopRejectsBadInput(t *testing.T) {
	m := NewBotManager(newBotScriptRunner())
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "coder"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	defer m.StopAll()
	m.SetQuestionWait(-1)

	if _, err := m.AskUser(context.Background(), "ghost", "q", []string{"a"}); err == nil {
		t.Fatal("unregistered bot must be rejected（外部会话不能借道挂起）")
	}
	if _, err := m.AskUser(context.Background(), "coder", "   ", []string{"a"}); err == nil {
		t.Fatal("empty question must be rejected")
	}
	if _, err := m.AskUser(context.Background(), "coder", "q", []string{" ", ""}); err == nil {
		t.Fatal("empty options must be rejected")
	}

	opts := make([]string, 12)
	for i := range opts {
		opts[i] = fmt.Sprintf("opt%d", i)
	}
	go func() { _, _ = m.AskUser(context.Background(), "coder", "选一个", opts) }()
	waitFor(t, "question shows up", func() bool { return len(m.PendingQuestions()) == 1 })
	if got := len(m.PendingQuestions()[0].Options); got != maxQuestionOptions {
		t.Fatalf("options kept = %d, want %d", got, maxQuestionOptions)
	}
	if err := m.AnswerQuestion(m.PendingQuestions()[0].ID, 0); err != nil {
		t.Fatalf("answer: %v", err)
	}
}

// TestQuestionHookFires：新问题挂起时通知宿主（桌面/TUI 用来提醒用户来答）。
func TestQuestionHookFires(t *testing.T) {
	m := NewBotManager(newBotScriptRunner())
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "coder"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	defer m.StopAll()
	m.SetQuestionWait(-1)

	var mu sync.Mutex
	var seen []PendingQuestion
	m.SetQuestionHook(func(q PendingQuestion) {
		mu.Lock()
		seen = append(seen, q)
		mu.Unlock()
	})

	go func() { _, _ = m.AskUser(context.Background(), "coder", "用哪个方案？", []string{"A", "B"}) }()
	waitFor(t, "hook fired", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seen) == 1
	})
	mu.Lock()
	q := seen[0]
	mu.Unlock()
	if q.Bot != "coder" || q.Question != "用哪个方案？" || q.ID == "" {
		t.Fatalf("hook payload: %+v", q)
	}
	if err := m.AnswerQuestion(q.ID, 0); err != nil {
		t.Fatalf("answer: %v", err)
	}
}

// askProbeRunner 在 bot 轮次里取交互器并真的问一次，用来验证常驻轮次
// 确实注入了 asker（没有注入就退化成 NO_ASKER，正是要防的回归）。
type askProbeRunner struct {
	mu  sync.Mutex
	out string
}

func (r *askProbeRunner) Run(ctx context.Context, def *AgentDef, input string) (string, int, error) {
	fn := tool.AskUserFromContext(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	if fn == nil {
		r.out = "NO_ASKER"
		return r.out, 0, nil
	}
	idx, err := fn("用哪个目录？", []string{"src", "test"})
	if err != nil {
		r.out = "ASK_ERR:" + err.Error()
		return r.out, 0, nil
	}
	r.out = fmt.Sprintf("PICKED_%d", idx)
	return r.out, 1, nil
}

func (r *askProbeRunner) result() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out
}

// TestResidentRoundInjectsAsker：常驻 bot 的一轮里 ask_user_question 有
// 交互器可用，并且答案真的回到模型手里（不是一句"环境不支持"）。
func TestResidentRoundInjectsAsker(t *testing.T) {
	r := &askProbeRunner{}
	m := NewBotManager(r)
	m.DisableWorktrees()
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "coder"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	defer m.StopAll()
	m.SetQuestionWait(-1)

	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if qs := m.PendingQuestions(); len(qs) == 1 {
				_ = m.AnswerQuestion(qs[0].ID, 1)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	if err := m.SendTo("coder", "干活"); err != nil {
		t.Fatalf("send: %v", err)
	}
	waitFor(t, "bot finished the round", func() bool { return r.result() != "" })
	if got := r.result(); got != "PICKED_1" {
		t.Fatalf("runner got %q, want PICKED_1（常驻轮次必须有可用的 asker）", got)
	}
}

// TestFilterToolDefsResidentKeepsAskUser：自定义 bot 文件只列了只读工具时，
// 常驻轮次仍保留 ask_user_question；一次性子代理不受影响。
func TestFilterToolDefsResidentKeepsAskUser(t *testing.T) {
	all := []types.ToolDef{
		{Name: "read_file"},
		{Name: tool.AskUserToolName},
		{Name: "bash"},
	}

	got := filterToolDefs(all, []string{"read_file"}, false)
	if len(got) != 1 || got[0].Name != "read_file" {
		t.Fatalf("one-shot subset = %+v, want only read_file", got)
	}

	got = filterToolDefs(all, []string{"read_file"}, true)
	if len(got) != 2 || got[0].Name != "read_file" || got[1].Name != tool.AskUserToolName {
		t.Fatalf("resident subset = %+v, want read_file + %s", got, tool.AskUserToolName)
	}

	// 名单里的大小写与空格不影响匹配；常驻轮次不重复注入。
	got = filterToolDefs(all, []string{" READ_FILE ", tool.AskUserToolName}, true)
	if len(got) != 2 {
		t.Fatalf("dedup subset = %+v, want 2 entries", got)
	}
}
