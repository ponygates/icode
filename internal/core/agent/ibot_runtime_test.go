package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/core/permission"
	"github.com/ponygates/icode/internal/core/tool"
	"github.com/ponygates/icode/internal/types"
)

// captureRunner 是带记忆能力的假执行器：记录每次 run 拿到的会话、目录、
// 是否可审批、上下文轮数——这些正是"常驻 bot"与一次性子代理的区别所在。
type captureRunner struct {
	mu      sync.Mutex
	replies map[string]string
	// replyFn 优先于 replies：按"第几次"作答（模拟"先派工、后汇总"）。
	replyFn map[string]func(n int) string
	tokens  int
	runs    []capturedRun
}

type capturedRun struct {
	name, session, dir, prompt string
	interactive                bool
	prefixRounds               int
}

func newCaptureRunner() *captureRunner {
	return &captureRunner{replies: map[string]string{}, replyFn: map[string]func(int) string{}, tokens: 5}
}

func (c *captureRunner) Run(ctx context.Context, def *AgentDef, input string) (string, int, error) {
	return c.RunContinued(ctx, def, input, nil)
}

func (c *captureRunner) RunContinued(ctx context.Context, def *AgentDef, input string, prefix []types.Message) (string, int, error) {
	c.mu.Lock()
	c.runs = append(c.runs, capturedRun{
		name:         def.Name,
		session:      tool.SessionIDFromContext(ctx),
		dir:          workDirFromContext(ctx),
		prompt:       input,
		interactive:  interactiveFromContext(ctx),
		prefixRounds: len(prefix) / 2,
	})
	n := 0
	for _, r := range c.runs {
		if r.name == def.Name {
			n++
		}
	}
	reply := c.replies[def.Name]
	if fn, ok := c.replyFn[def.Name]; ok {
		reply = fn(n)
	}
	c.mu.Unlock()
	return reply, c.tokens, nil
}

func (c *captureRunner) runsFor(name string) []capturedRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []capturedRun
	for _, r := range c.runs {
		if r.name == name {
			out = append(out, r)
		}
	}
	return out
}

// TestIBotRunsUnderOwnSessionWithMemory：bot 在自己的会话里执行（不再
// 回退到主对话的会话），并且第二轮带着第一轮的输入输出续跑。
func TestIBotRunsUnderOwnSessionWithMemory(t *testing.T) {
	r := newCaptureRunner()
	r.replies["worker"] = "好的，已处理"
	m := NewBotManager(r)
	defer m.StopAll()
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "worker"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	_ = m.SendTo("worker", "第一件事")
	waitFor(t, "first round", func() bool { return len(r.runsFor("worker")) == 1 })
	_ = m.SendTo("worker", "第二件事")
	waitFor(t, "second round", func() bool { return len(r.runsFor("worker")) == 2 })

	first, second := r.runsFor("worker")[0], r.runsFor("worker")[1]
	if first.session != "ibot:worker" {
		t.Fatalf("session = %q, want ibot:worker（bot 必须有自己的会话）", first.session)
	}
	if !first.interactive {
		t.Fatal("bot run must be interactive (approval-capable)")
	}
	if first.prefixRounds != 0 {
		t.Fatalf("first round prefix = %d, want 0", first.prefixRounds)
	}
	if second.prefixRounds != 1 {
		t.Fatalf("second round prefix = %d rounds, want 1（跨轮记忆）", second.prefixRounds)
	}
}

// TestWorkDirTravelsFromCoderToReviewer：审查者必须在编码者的工作目录
// 里读代码。消息带进来的目录随 result / @路由 一路传下去。
func TestWorkDirTravelsFromCoderToReviewer(t *testing.T) {
	r := newCaptureRunner()
	// lead 第 1 轮派工，之后收到 result 只汇总（不再 @ 人）。
	r.replyFn["lead"] = func(n int) string {
		if n == 1 {
			return "@coder 实现 X\n@reviewer 审查 X"
		}
		return "汇总：X 已实现并通过审查"
	}
	r.replies["coder"] = "已实现 X"
	r.replies["reviewer"] = "审查通过"
	m := NewBotManager(r)
	m.DisableWorktrees()
	m.RegisterDefaults()
	defer m.StopAll()

	wt := filepath.Join(t.TempDir(), "coder-wt")
	if err := m.bus.Send(BotMessage{From: "user", To: "lead", Type: "user", Content: "做 X", WorkDir: wt}); err != nil {
		t.Fatalf("send: %v", err)
	}
	waitFor(t, "reviewer ran", func() bool { return len(r.runsFor("reviewer")) == 1 })
	time.Sleep(150 * time.Millisecond)
	if got := len(r.runsFor("reviewer")); got != 1 {
		t.Fatalf("reviewer ran %d times, want exactly 1. bus=%+v", got, m.Bus().History())
	}

	rev := r.runsFor("reviewer")[0]
	if rev.dir != wt {
		t.Fatalf("reviewer ran in %q, want coder's worktree %q", rev.dir, wt)
	}
	if !strings.Contains(rev.prompt, "[工作目录] "+wt) {
		t.Fatalf("reviewer prompt lacks the work dir header: %q", rev.prompt)
	}
	// coder 的 result 把目录交给了 lead。
	var carried bool
	for _, msg := range m.Bus().History() {
		if msg.From == "coder" && msg.To == "lead" && msg.WorkDir == wt {
			carried = true
		}
	}
	if !carried {
		t.Fatal("coder's result did not carry the work dir to lead")
	}
}

// TestApprovalLoopResolveTimeoutAndStopAll：需确认的调用挂起等人；批准
// 放行、超时拒绝、小队停止时按拒绝收场；非 bot 会话不走这条通道。
func TestApprovalLoopResolveTimeoutAndStopAll(t *testing.T) {
	m := NewBotManager(newBotScriptRunner())
	m.Register(&BotDef{Agent: AgentDef{Name: "coder"}})
	defer m.StopAll()
	m.SetApprovalWait(300 * time.Millisecond)
	act := permission.Action{Tool: "bash", Command: "go test ./..."}
	res := permission.CheckResult{Decision: permission.DecisionAsk, Prompt: "run tests", Severity: permission.SeverityMedium}

	// 1) 批准放行。
	got := make(chan permission.Decision, 1)
	go func() { got <- m.Ask(context.Background(), "ibot:coder", act, res) }()
	waitFor(t, "pending shows up", func() bool { return len(m.Pending()) == 1 })
	p := m.Pending()[0]
	if p.Bot != "coder" || p.Tool != "bash" || p.Command != "go test ./..." {
		t.Fatalf("pending snapshot: %+v", p)
	}
	if st := m.Status()[0]; st.Pending != 1 {
		t.Fatalf("status.Pending = %d, want 1", st.Pending)
	}
	if err := m.Resolve(p.ID, permission.DecisionAllow); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if d := <-got; d != permission.DecisionAllow {
		t.Fatalf("decision = %v, want allow", d)
	}
	if len(m.Pending()) != 0 {
		t.Fatal("resolved request must leave the pending list")
	}
	if err := m.Resolve(p.ID, permission.DecisionAllow); err == nil {
		t.Fatal("resolving an already-settled id must fail")
	}

	// 2) 超时 → 拒绝。
	m.SetApprovalWait(40 * time.Millisecond)
	if d := m.Ask(context.Background(), "ibot:coder", act, res); d != permission.DecisionDeny {
		t.Fatalf("timed-out ask = %v, want deny", d)
	}

	// 3) 非 bot 会话一律拒绝。
	if d := m.Ask(context.Background(), "main-session", act, res); d != permission.DecisionDeny {
		t.Fatal("non-bot session must be denied")
	}

	// 4) StopAll 把挂起的审批按拒绝收掉，不留下等待的 goroutine。
	m.SetApprovalWait(-time.Second) // 一直等
	got2 := make(chan permission.Decision, 1)
	go func() { got2 <- m.Ask(context.Background(), "ibot:coder", act, res) }()
	waitFor(t, "pending again", func() bool { return len(m.Pending()) == 1 })
	m.StopAll()
	select {
	case d := <-got2:
		if d != permission.DecisionDeny {
			t.Fatalf("StopAll decision = %v, want deny", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StopAll left an approval waiting forever")
	}
}

// TestStopAllThenRestartKeepsMemory：stop 不是单行道——start 用留档的
// 定义重建小队，且重启后的 bot 仍带着之前的记忆。
func TestStopAllThenRestartKeepsMemory(t *testing.T) {
	r := newCaptureRunner()
	r.replies["worker"] = "好的"
	m := NewBotManager(r)
	m.Register(&BotDef{Agent: AgentDef{Name: "worker", SystemPrompt: "x"}, Identity: "记忆工"})
	_ = m.SendTo("worker", "原任务是修登录 bug")
	waitFor(t, "one round", func() bool { return len(r.runsFor("worker")) == 1 })
	m.StopAll()
	for _, st := range m.Status() {
		if st.Status != "stopped" {
			t.Fatalf("after StopAll status = %s", st.Status)
		}
	}
	if err := m.SendTo("worker", "还在吗"); err == nil {
		t.Fatal("stopped bot must not accept messages")
	}

	if n := m.RestartAll(); n != 1 {
		t.Fatalf("RestartAll = %d, want 1", n)
	}
	st := m.Status()[0]
	if st.Status != "idle" || st.Identity != "记忆工" || st.Rounds != 1 {
		t.Fatalf("restarted bot state: %+v", st)
	}
	_ = m.SendTo("worker", "继续")
	waitFor(t, "round after restart", func() bool { return len(r.runsFor("worker")) == 2 })
	if got := r.runsFor("worker")[1].prefixRounds; got != 1 {
		t.Fatalf("memory lost across restart: prefix = %d rounds", got)
	}
	// 正在运行的 bot 不被 RestartAll 动到。
	if n := m.RestartAll(); n != 0 {
		t.Fatalf("RestartAll on a live squad = %d, want 0", n)
	}
}

// TestDailyTokenBudgetPausesBot：日预算用尽后不再调用模型，回一段
// 说明文字，而不是报错或继续烧。
func TestDailyTokenBudgetPausesBot(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["spender"] = func(n int) string { return "花了" }
	r.tokensOf["spender"] = 60
	m := NewBotManager(r)
	defer m.StopAll()
	m.Register(&BotDef{Agent: AgentDef{Name: "spender"}, DailyTokenBudget: 100})
	for i := 0; i < 3; i++ {
		_ = m.SendTo("spender", "花钱")
	}
	waitFor(t, "all three handled", func() bool {
		for _, st := range m.Status() {
			if st.Rounds == 3 {
				return true
			}
		}
		return false
	})
	if got := len(r.seen("spender")); got != 2 {
		t.Fatalf("model ran %d times, want 2（第三次应被预算挡住）", got)
	}
	st := m.Status()[0]
	if !strings.Contains(st.LastOutput, "预算") {
		t.Fatalf("third round output: %q", st.LastOutput)
	}
	if st.TokensToday != 120 || st.DailyBudget != 100 {
		t.Fatalf("budget fields: %+v", st)
	}
}

// TestKeywordWakeBackoff：同一句话在退避窗口内只唤醒一次，换一句照常。
func TestKeywordWakeBackoff(t *testing.T) {
	r := newBotScriptRunner()
	m := NewBotManager(r)
	defer m.StopAll()
	m.Register(&BotDef{Agent: AgentDef{Name: "watch"}, WakeKeywords: []string{"审查"}})
	if hit := m.WakeMatching("审查这段代码"); len(hit) != 1 {
		t.Fatalf("first wake hit = %v", hit)
	}
	if hit := m.WakeMatching("审查这段代码"); len(hit) != 0 {
		t.Fatalf("identical prompt within backoff hit = %v, want none", hit)
	}
	if hit := m.WakeMatching("审查另一段代码"); len(hit) != 1 {
		t.Fatalf("different prompt hit = %v, want [watch]", hit)
	}
	// 过了窗口，同一句话可以再次唤醒。
	b := m.bots["watch"]
	b.mu.Lock()
	b.lastKWAt = time.Now().Add(-botKeywordBackoff - time.Second)
	b.mu.Unlock()
	if hit := m.WakeMatching("审查另一段代码"); len(hit) != 1 {
		t.Fatalf("after backoff hit = %v, want [watch]", hit)
	}
	// 停止的 bot 不参与唤醒。
	m.StopAll()
	if hit := m.WakeMatching("审查代码"); len(hit) != 0 {
		t.Fatalf("stopped bot woken: %v", hit)
	}
}

// TestRouteGuardsHopsSelfAndBullets：@路由的三条护栏——跳数封顶、不
// 给自己发、容忍列表符号前缀。
func TestRouteGuardsHopsSelfAndBullets(t *testing.T) {
	bus := NewBotBus()
	bus.Subscribe("coder")
	bus.Subscribe("reviewer")
	// 模型爱写成列表项：照样要路由。
	if got := routeBotReply(BotMessage{From: "lead"}, "- @coder 实现功能 X\n@reviewer：审查 X", bus); len(got) != 2 {
		t.Fatalf("routed = %v, want [coder reviewer]", got)
	}
	for _, msg := range bus.History() {
		if msg.Hops != 1 {
			t.Fatalf("hop count = %d, want 1: %+v", msg.Hops, msg)
		}
	}
	// 自己 @ 自己：死循环的起点，不转发。
	before := len(bus.History())
	if got := routeBotReply(BotMessage{From: "coder"}, "@coder 再来一次", bus); len(got) != 0 || len(bus.History()) != before {
		t.Fatalf("self-route must be dropped: routed=%v", got)
	}
	// 跳数到顶：不再接力（发出后会超过上限的那一跳被丢弃）。
	if got := routeBotReply(BotMessage{From: "lead", Hops: maxBotHops}, "@coder 实现功能 X", bus); len(got) != 0 {
		t.Fatalf("route that would exceed the hop limit must be dropped: %v", got)
	}
	if got := routeBotReply(BotMessage{From: "lead", Hops: maxBotHops - 1}, "@coder 实现功能 X", bus); len(got) != 1 {
		t.Fatalf("the last allowed hop should still go: %v", got)
	}
	for _, msg := range bus.History()[before+1:] {
		if msg.Hops != maxBotHops {
			t.Fatalf("last hop message Hops = %d, want %d", msg.Hops, maxBotHops)
		}
	}
}

// TestCompleteAndAskHooks：宿主能收到"完成"与"请求审批"两种回调。
func TestCompleteAndAskHooks(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["worker"] = func(n int) string { return "干完了" }
	m := NewBotManager(r)
	defer m.StopAll()
	var mu sync.Mutex
	var done []BotEvent
	var asked []PendingApproval
	m.SetCompleteHook(func(ev BotEvent) { mu.Lock(); done = append(done, ev); mu.Unlock() })
	m.SetAskHook(func(p PendingApproval) { mu.Lock(); asked = append(asked, p); mu.Unlock() })
	m.Register(&BotDef{Agent: AgentDef{Name: "worker"}})
	_ = m.SendTo("worker", "干活")
	waitFor(t, "complete hook", func() bool { mu.Lock(); defer mu.Unlock(); return len(done) == 1 })
	mu.Lock()
	ev := done[0]
	mu.Unlock()
	if ev.Name != "worker" || !strings.Contains(ev.Output, "干完了") || ev.ErrMsg != "" {
		t.Fatalf("complete event: %+v", ev)
	}
	m.SetApprovalWait(10 * time.Millisecond)
	_ = m.Ask(context.Background(), "ibot:worker", permission.Action{Tool: "bash", Command: "make"}, permission.CheckResult{Decision: permission.DecisionAsk})
	mu.Lock()
	n := len(asked)
	mu.Unlock()
	if n != 1 {
		t.Fatalf("ask hook called %d times, want 1", n)
	}
	// 回调里 panic 不能波及事件循环。
	m.SetCompleteHook(func(BotEvent) { panic("hook bug") })
	_ = m.SendTo("worker", "再干一次")
	waitFor(t, "survives hook panic", func() bool {
		for _, st := range m.Status() {
			return st.Rounds == 2 && st.Status == "idle"
		}
		return false
	})
}

// TestBotLogRoundTrip：落盘的轮次能被下一个进程里的同名 bot 读回来——
// 跨进程的记忆。
func TestBotLogRoundTrip(t *testing.T) {
	dir := t.TempDir()
	r := newCaptureRunner()
	r.replies["worker"] = "上次做到一半"
	m := NewBotManager(r)
	m.SetLogDir(dir)
	m.Register(&BotDef{Agent: AgentDef{Name: "worker"}})
	_ = m.SendTo("worker", "原任务")
	waitFor(t, "round done", func() bool { return len(r.runsFor("worker")) == 1 })
	waitFor(t, "log written", func() bool {
		_, err := os.Stat(filepath.Join(dir, "worker.jsonl"))
		return err == nil
	})
	m.StopAll()

	// 新进程：同名 bot 注册时从磁盘恢复记忆。
	m2 := NewBotManager(newCaptureRunner())
	defer m2.StopAll()
	m2.SetLogDir(dir)
	m2.Register(&BotDef{Agent: AgentDef{Name: "worker"}})
	if got := len(m2.bots["worker"].hist); got != 2 {
		t.Fatalf("restored history = %d messages, want 2", got)
	}
	// 不开落盘的管理器不碰磁盘。
	m3 := NewBotManager(newCaptureRunner())
	defer m3.StopAll()
	m3.Register(&BotDef{Agent: AgentDef{Name: "stranger"}})
	if m3.bots["stranger"].logPath != "" {
		t.Fatal("log path set without opt-in")
	}
}

// TestLoadBotFileDailyBudget：文件里写了 daily_token_budget 就以它为准，
// 不写则取缺省值。
func TestLoadBotFileDailyBudget(t *testing.T) {
	dir := t.TempDir()
	writeBotFile(t, dir, "capped.md", "---\ndaily_token_budget: 5000\n---\n capped bot\n")
	writeBotFile(t, dir, "uncapped.md", "---\n---\nplain bot\n")
	defs := LoadBotDefs(dir)
	byName := map[string]int{}
	for _, d := range defs {
		byName[d.Agent.Name] = d.DailyTokenBudget
	}
	if byName["capped"] != 5000 {
		t.Fatalf("capped budget = %d, want 5000", byName["capped"])
	}
	if byName["uncapped"] != defaultFileBotDailyTokens {
		t.Fatalf("default budget = %d, want %d", byName["uncapped"], defaultFileBotDailyTokens)
	}
}

// blockingBotRunner 挂到 ctx 取消，用来验证单 bot 中断不会杀常驻循环。
type blockingBotRunner struct {
	started chan struct{}
	once    sync.Once
}

func (r *blockingBotRunner) Run(ctx context.Context, def *AgentDef, input string) (string, int, error) {
	r.once.Do(func() { close(r.started) })
	<-ctx.Done()
	return "partial output", 7, ctx.Err()
}

func TestInterruptStopsOnlyCurrentRound(t *testing.T) {
	r := &blockingBotRunner{started: make(chan struct{})}
	m := NewBotManager(r)
	defer m.StopAll()
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "worker"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.SendTo("worker", "长任务"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.started:
	case <-time.After(2 * time.Second):
		t.Fatal("bot never started")
	}
	if err := m.Interrupt("worker"); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	waitFor(t, "round settles", func() bool {
		st := m.Status()[0]
		return st.Status == "idle" && st.Current == ""
	})
	turns, err := m.Transcript("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 || turns[0].Status != "interrupted" {
		t.Fatalf("transcript = %+v, want one interrupted turn", turns)
	}
	if turns[0].Output != "partial output" {
		t.Fatalf("partial output lost: %q", turns[0].Output)
	}
	if st := m.Status()[0]; st.Status != "idle" || st.Rounds != 1 {
		t.Fatalf("resident loop did not survive interrupt: %+v", st)
	}
	if err := m.Interrupt("worker"); err == nil {
		t.Fatal("interrupting an idle bot must fail")
	}
}

func TestResetClearsConversationMemory(t *testing.T) {
	r := newCaptureRunner()
	r.replies["worker"] = "好的"
	m := NewBotManager(r)
	defer m.StopAll()
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "worker"}}); err != nil {
		t.Fatal(err)
	}
	_ = m.SendTo("worker", "第一件事")
	waitFor(t, "first round", func() bool { return len(r.runsFor("worker")) == 1 })
	if err := m.Reset("worker"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if turns, _ := m.Transcript("worker"); len(turns) != 0 {
		t.Fatalf("reset left transcript turns: %+v", turns)
	}
	_ = m.SendTo("worker", "新对话")
	waitFor(t, "round after reset", func() bool { return len(r.runsFor("worker")) == 2 })
	if got := r.runsFor("worker")[1].prefixRounds; got != 0 {
		t.Fatalf("reset kept old memory: prefix = %d rounds", got)
	}
}
