package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// botScriptRunner 按名字返回固定回复（带次数感知），模拟各 bot 的模型行为。
type botScriptRunner struct {
	mu       sync.Mutex
	replies  map[string]func(n int) string
	inputs   []string // 收到的全部 prompt（跨 bot 顺序记录）
	tokensOf map[string]int
}

func newBotScriptRunner() *botScriptRunner {
	return &botScriptRunner{
		replies:  map[string]func(n int) string{},
		tokensOf: map[string]int{},
	}
}

func (s *botScriptRunner) Run(ctx context.Context, def *AgentDef, input string) (string, int, error) {
	s.mu.Lock()
	fn, ok := s.replies[def.Name]
	s.inputs = append(s.inputs, def.Name+": "+input)
	n := 0
	for _, in := range s.inputs {
		if strings.HasPrefix(in, def.Name+": ") {
			n++
		}
	}
	tok := s.tokensOf[def.Name]
	s.mu.Unlock()
	if !ok {
		return "(no script for " + def.Name + ")", 10, nil
	}
	return fn(n), tok, nil
}

func (s *botScriptRunner) seen(name string) []string {
	var out []string
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, in := range s.inputs {
		if strings.HasPrefix(in, name+": ") {
			out = append(out, in)
		}
	}
	return out
}

// waitFor 轮询 cond 直到为真或超时（事件循环是异步的）。
func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: condition not met within 5s", desc)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestBotBusRouting 覆盖总线基础：注册投递、未注册报错、历史有界。
func TestBotBusRouting(t *testing.T) {
	bus := NewBotBus()
	in := bus.Subscribe("a")
	if err := bus.Send(BotMessage{From: "user", To: "a", Content: "hi"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	select {
	case msg := <-in:
		if msg.Content != "hi" || msg.From != "user" {
			t.Fatalf("unexpected message: %+v", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("message not delivered")
	}
	if err := bus.Send(BotMessage{To: "ghost", Content: "x"}); err == nil {
		t.Fatal("send to unregistered bot must fail")
	}
	// History records delivered messages only.
	if h := bus.History(); len(h) != 1 {
		t.Fatalf("history len = %d, want 1", len(h))
	}
}

// TestBotBusInboxCapDrops：投递箱满时丢弃并计数，不阻塞发送方。
func TestBotBusInboxCapDrops(t *testing.T) {
	bus := NewBotBus()
	bus.Subscribe("a")
	for i := 0; i < inboxCap; i++ {
		if err := bus.Send(BotMessage{To: "a", Content: fmt.Sprint(i)}); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if err := bus.Send(BotMessage{To: "a", Content: "overflow"}); err == nil {
		t.Fatal("overflow send must fail")
	}
	if bus.Dropped() != 1 {
		t.Fatalf("dropped = %d, want 1", bus.Dropped())
	}
}

// TestIBotLifecycle：注册→用户发消息→异步消费→状态流转→停止。
func TestIBotLifecycle(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["worker"] = func(n int) string { return fmt.Sprintf("第 %d 次回复", n) }
	m := NewBotManager(r)
	defer m.StopAll()

	if err := m.Register(&BotDef{
		Agent:    AgentDef{Name: "worker", SystemPrompt: "test"},
		Identity: "测试工",
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "worker"}}); err == nil {
		t.Fatal("duplicate register must fail")
	}

	if err := m.SendTo("worker", "干活"); err != nil {
		t.Fatalf("send: %v", err)
	}
	waitFor(t, "bot consumes message", func() bool {
		return m.Status()[0].Rounds == 1
	})
	st := m.Status()[0]
	if st.Status != "idle" || st.LastOutput != "第 1 次回复" || st.Identity != "测试工" {
		t.Fatalf("unexpected status: %+v", st)
	}
	// 事件循环的 prompt 携带消息来源与类型。
	if got := r.seen("worker"); len(got) != 1 || !strings.Contains(got[0], "user") {
		t.Fatalf("prompt not formatted with sender: %v", r.seen("worker"))
	}
}

// TestIBotAtRouting：bot 输出中的 `@name 内容` 行被转发，正文回复发件人。
// 三 bot 协同流（M1 验收）：lead 派工 → coder/reviewer 执行 → result 回 lead
// → lead 汇总——全链路走通，且 result 不触发回环（无 ping-pong）。
func TestIBotAtRouting(t *testing.T) {
	r := newBotScriptRunner()
	// lead 第 1 轮（用户任务）派工；第 2/3 轮收到同伴 result 后输出汇总。
	r.replies["lead"] = func(n int) string {
		switch n {
		case 1:
			return "@coder 实现功能 X\n@reviewer 审查功能 X 的实现"
		default:
			return "汇总：功能 X 已实现并通过审查"
		}
	}
	r.replies["coder"] = func(n int) string { return "已实现 X，测试通过" }
	r.replies["reviewer"] = func(n int) string { return "审查通过" }

	m := NewBotManager(r)
	m.DisableWorktrees() // 假执行器：内置 coder 不要真的建 worktree
	m.RegisterDefaults()
	defer m.StopAll()

	if err := m.SendTo("lead", "做功能 X"); err != nil {
		t.Fatalf("send: %v", err)
	}
	waitFor(t, "coder got tasked", func() bool { return len(r.seen("coder")) >= 1 })
	waitFor(t, "reviewer got tasked", func() bool { return len(r.seen("reviewer")) >= 1 })
	// lead 共消费 3 条：用户任务 + coder result + reviewer result（顺序不定）。
	waitFor(t, "lead consumed both results", func() bool { return len(r.seen("lead")) >= 3 })
	// 关键回归：result 不回环——coder/reviewer 各只跑 1 轮，lead 恰好 3 轮。
	time.Sleep(100 * time.Millisecond)
	if got := len(r.seen("coder")); got != 1 {
		t.Fatalf("coder ran %d rounds, want 1 (result must not ping-pong)", got)
	}
	if got := len(r.seen("reviewer")); got != 1 {
		t.Fatalf("reviewer ran %d rounds, want 1", got)
	}
	if got := len(r.seen("lead")); got != 3 {
		t.Fatalf("lead ran %d rounds, want 3", got)
	}
	// coder 收到的派工内容来自 lead 输出中的 @行。
	if got := r.seen("coder")[0]; !strings.Contains(got, "实现功能 X") {
		t.Fatalf("coder task content: %s", got)
	}
	// lead 的第 2/3 轮输入是两位同伴的 result（顺序无关）。
	merged := r.seen("lead")[1] + "\n" + r.seen("lead")[2]
	for _, want := range []string{"来自 coder 的消息 / result", "已实现 X", "来自 reviewer 的消息 / result", "审查通过"} {
		if !strings.Contains(merged, want) {
			t.Fatalf("lead result inputs missing %q in: %s", want, merged)
		}
	}
	// 总线历史包含 task 与 result 两类消息。
	var sawTask, sawResult bool
	for _, msg := range m.Bus().History() {
		if msg.Type == "task" && msg.To == "coder" {
			sawTask = true
		}
		if msg.Type == "result" && msg.To == "lead" {
			sawResult = true
		}
	}
	if !sawTask || !sawResult {
		t.Fatalf("bus history missing task/result: task=%v result=%v", sawTask, sawResult)
	}
	// lead 的最终输出是汇总。
	var final string
	for _, st := range m.Status() {
		if st.Name == "lead" {
			final = st.LastOutput
		}
	}
	if !strings.Contains(final, "汇总") {
		t.Fatalf("lead final output: %q", final)
	}
}

// TestManagerWakeMatching：关键词唤醒只命中配置了唤醒词且匹配的 bot。
func TestManagerWakeMatching(t *testing.T) {
	r := newBotScriptRunner()
	m := NewBotManager(r)
	defer m.StopAll()
	m.Register(&BotDef{
		Agent:        AgentDef{Name: "coder"},
		WakeKeywords: []string{"实现", "修复"},
	})
	m.Register(&BotDef{
		Agent:        AgentDef{Name: "reviewer"},
		WakeKeywords: []string{"审查"},
	})
	m.Register(&BotDef{Agent: AgentDef{Name: "quiet"}})

	hit := m.WakeMatching("帮我实现登录功能")
	if len(hit) != 1 || hit[0] != "coder" {
		t.Fatalf("wake hit = %v, want [coder]", hit)
	}
	hit = m.WakeMatching("请审查这段代码")
	if len(hit) != 1 || hit[0] != "reviewer" {
		t.Fatalf("wake hit = %v, want [reviewer]", hit)
	}
	if hit := m.WakeMatching("随便聊聊"); len(hit) != 0 {
		t.Fatalf("no keyword should hit, got %v", hit)
	}
	waitFor(t, "woken bot consumed", func() bool {
		for _, st := range m.Status() {
			if st.Name == "coder" && st.Rounds == 1 {
				return true
			}
		}
		return false
	})
}

// TestManagerStopAll：停止后状态 stopped、投递箱注销、不再消费。
func TestManagerStopAll(t *testing.T) {
	r := newBotScriptRunner()
	m := NewBotManager(r)
	m.Register(&BotDef{Agent: AgentDef{Name: "solo"}})
	m.StopAll()
	for _, st := range m.Status() {
		if st.Status != "stopped" {
			t.Fatalf("bot %s status = %s, want stopped", st.Name, st.Status)
		}
	}
	if err := m.SendTo("solo", "还在吗"); err == nil {
		t.Fatal("send to stopped bot must fail (inbox unsubscribed)")
	}
}

// TestStripRoutes：路由行剥离后剩下的才是回复正文。
func TestStripRoutes(t *testing.T) {
	out := "@coder 做事\n正文第一行\n@reviewer 审查\n正文第二行"
	got := stripRoutes(out)
	if strings.Contains(got, "@coder") || strings.Contains(got, "@reviewer") {
		t.Fatalf("routes not stripped: %q", got)
	}
	if !strings.Contains(got, "正文第一行") || !strings.Contains(got, "正文第二行") {
		t.Fatalf("body lost: %q", got)
	}
}

// TestRosterSummary：群花名册列出成员、标记主 bot 与自己；空群不渲染头部。
func TestRosterSummary(t *testing.T) {
	r := newBotScriptRunner()
	m := NewBotManager(r)
	m.DisableWorktrees()
	m.RegisterDefaults()
	defer m.StopAll()

	roster := m.RosterSummary("coder")
	if !strings.Contains(roster, "## SQUAD ROSTER") {
		t.Fatalf("roster missing header:\n%s", roster)
	}
	for _, want := range []string{"lead", "coder", "reviewer", "GROUP LEADER"} {
		if !strings.Contains(roster, want) {
			t.Fatalf("roster missing %q:\n%s", want, roster)
		}
	}
	if !strings.Contains(roster, "coder (you)") {
		t.Fatalf("roster did not mark self (coder):\n%s", roster)
	}
	if strings.Contains(roster, "lead (you)") || strings.Contains(roster, "reviewer (you)") {
		t.Fatalf("roster marked a non-self bot as (you):\n%s", roster)
	}

	// 空群：不渲染头部，不报错。
	empty := NewBotManager(newBotScriptRunner())
	if got := empty.RosterSummary("x"); got != "" {
		t.Fatalf("empty roster = %q, want empty", got)
	}
}
