package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/core/agent"
	"github.com/ponygates/icode/internal/core/permission"
)

// fakeBotRunner satisfies agent's unexported botRunner interface structurally:
// any "Run(ctx, def, input) (string, int, error)" type works, so the TUI
// tests can drive a real BotManager without a live provider.
type fakeBotRunner struct{}

func (fakeBotRunner) Run(ctx context.Context, def *agent.AgentDef, input string) (string, int, error) {
	return "ok", 1, nil
}

// newBotsTUI builds a TUI whose callback exposes a real BotManager with the
// default squad registered (lead/coder/reviewer).
func newBotsTUI(t *testing.T) *TUI {
	return newBotsTUIWithRunner(t, fakeBotRunner{})
}

// newBotsTUIWithRunner lets a test script the runner (e.g. the ibot-forge
// generator for /bots create) instead of the canned "ok".
func newBotsTUIWithRunner(t *testing.T, r botRunnerAlias) *TUI {
	t.Helper()
	m := agent.NewBotManager(r)
	m.DisableWorktrees() // 假执行器：内置 coder 不要真的建 worktree
	m.RegisterDefaults()
	t.Cleanup(m.StopAll)
	tu := newTestTUI()
	tu.callback = &testCallback{bots: m}
	return tu
}

// botRunnerAlias is the structural botRunner contract (agent 包未导出的
// 接口，这里用别名示意可替换；实际类型由各 fake 提供)。
type botRunnerAlias = interface {
	Run(ctx context.Context, def *agent.AgentDef, input string) (string, int, error)
}

// TestSubmitSlashBotsTell：派活给主 bot——默认 lead；换主后派给新主。
func TestSubmitSlashBotsTell(t *testing.T) {
	tu := newBotsTUI(t)
	tu.submit("/bots tell 整理待办清单")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "★lead") {
		t.Errorf("/bots tell did not name the leader:\n%s", joined)
	}
	// 消息确实进了总线（From=user → To=lead）。
	found := false
	for _, msg := range tu.callback.(*testCallback).bots.Bus().History() {
		if msg.To == "lead" && msg.From == "user" && strings.Contains(msg.Content, "待办清单") {
			found = true
		}
	}
	if !found {
		t.Errorf("tell message not on the bus: %+v", tu.callback.(*testCallback).bots.Bus().History())
	}

	// 换主 bot 后 tell 派给新主。
	tu2 := newBotsTUI(t)
	tu2.submit("/bots leader coder")
	tu2.submit("/bots tell 重构 utils")
	joined = strings.Join(messagesText(tu2), "\n")
	if !strings.Contains(joined, "已设为 ★coder") {
		t.Errorf("/bots leader set output missing:\n%s", joined)
	}
	if !strings.Contains(joined, "★coder") {
		t.Errorf("/bots tell after leader change did not name coder:\n%s", joined)
	}
	for _, msg := range tu2.callback.(*testCallback).bots.Bus().History() {
		if msg.From == "user" && msg.To == "coder" && strings.Contains(msg.Content, "重构") {
			return
		}
	}
	t.Errorf("tell after leader change not delivered to coder")
}

// TestSubmitSlashBotsLeaderView：无参查看主 bot；未知名字报错。
func TestSubmitSlashBotsLeaderView(t *testing.T) {
	tu := newBotsTUI(t)
	tu.submit("/bots leader")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "当前主 bot: ★lead") {
		t.Errorf("/bots leader view output:\n%s", joined)
	}
	tu.submit("/bots leader ghost")
	joined = strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "设置失败") {
		t.Errorf("/bots leader unknown must error:\n%s", joined)
	}
}

// TestSubmitSlashBotsRemoveAdd：移出普通成员后 add 加回（内置阵容）；
// 移除主 bot 被拒。
func TestSubmitSlashBotsRemoveAdd(t *testing.T) {
	tu := newBotsTUI(t)
	tu.submit("/bots remove reviewer")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "@reviewer 已移出群") {
		t.Errorf("/bots remove output:\n%s", joined)
	}
	// 面板不再列出 reviewer（只看最后一条消息——前面的回执里本来就有名字）。
	tu.submit("/bots")
	msgs := messagesText(tu)
	panel := msgs[len(msgs)-1]
	if strings.Contains(panel, "reviewer") {
		t.Errorf("reviewer still on the panel after remove:\n%s", panel)
	}
	// 加回来。
	tu.submit("/bots add reviewer")
	joined = strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "@reviewer 已入群") {
		t.Errorf("/bots add output:\n%s", joined)
	}
	// 移除主 bot 被拒（先换主）。
	tu.submit("/bots remove lead")
	joined = strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "移除失败") || !strings.Contains(joined, "主 bot") {
		t.Errorf("removing the leader must be refused:\n%s", joined)
	}
}

// TestSubmitSlashBotsPanelLeaderStar：面板上主 bot 带 ★，且提示
// tell/leader 用法。
func TestSubmitSlashBotsPanelLeaderStar(t *testing.T) {
	tu := newBotsTUI(t)
	tu.submit("/bots")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "★lead") {
		t.Errorf("panel missing leader star:\n%s", joined)
	}
	if !strings.Contains(joined, "/bots tell") {
		t.Errorf("panel missing tell hint:\n%s", joined)
	}
}

// TestSubmitSlashBotsNoEngine：引擎/回调缺失时给出友好提示而非 panic。
func TestSubmitSlashBotsNoEngine(t *testing.T) {
	tu := newTestTUI() // nil callback
	tu.submit("/bots")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "引擎未初始化") {
		t.Errorf("/bots without engine did not print the friendly message:\n%s", joined)
	}
}

// TestSubmitSlashBotsList：默认阵容全部渲染，含名字与身份。
func TestSubmitSlashBotsList(t *testing.T) {
	tu := newBotsTUI(t)
	tu.submit("/bots")
	joined := strings.Join(messagesText(tu), "\n")
	for _, name := range []string{"lead", "coder", "reviewer"} {
		if !strings.Contains(joined, name) {
			t.Errorf("/bots list missing %s:\n%s", name, joined)
		}
	}
	if !strings.Contains(joined, "iBot 常驻小队") {
		t.Errorf("/bots list missing panel header:\n%s", joined)
	}
}

// TestSubmitSlashBotsSend：直发消息进目标 bot 的投递箱；未知 bot 报错。
func TestSubmitSlashBotsSend(t *testing.T) {
	tu := newBotsTUI(t)
	tu.submit("/bots send coder 修复登录 bug")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "已投递给 coder") {
		t.Errorf("/bots send produced no delivery confirmation:\n%s", joined)
	}
	// 消息确实进了总线历史（From=user → To=coder）。
	found := false
	m := tu.callback.(*testCallback).bots
	for _, msg := range m.Bus().History() {
		if msg.To == "coder" && msg.From == "user" && strings.Contains(msg.Content, "登录 bug") {
			found = true
		}
	}
	if !found {
		t.Errorf("sent message not on the bus: %+v", m.Bus().History())
	}

	// 未知 bot → 错误提示，不 panic。
	tu2 := newBotsTUI(t)
	tu2.submit("/bots send ghost 你好")
	joined = strings.Join(messagesText(tu2), "\n")
	if !strings.Contains(joined, "发送失败") {
		t.Errorf("/bots send to unknown bot produced no error:\n%s", joined)
	}
}

// TestSubmitSlashBotsSendUsage：缺参数时打印用法。
func TestSubmitSlashBotsSendUsage(t *testing.T) {
	tu := newBotsTUI(t)
	tu.submit("/bots send coder")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "用法: /bots send") {
		t.Errorf("/bots send without message produced no usage:\n%s", joined)
	}
}

// TestSubmitSlashBotsStop：stop 后 bot 全部 stopped。
func TestSubmitSlashBotsStop(t *testing.T) {
	tu := newBotsTUI(t)
	tu.submit("/bots stop")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "已停止全部 iBot") {
		t.Errorf("/bots stop produced no confirmation:\n%s", joined)
	}
	for _, st := range tu.callback.(*testCallback).bots.Status() {
		if st.Status != "stopped" {
			t.Errorf("bot %s still %q after stop", st.Name, st.Status)
		}
	}
}

// TestSubmitSlashBotsApproveAndDeny：挂起的审批在 /bots 面板里可见，
// approve all 放行、未知编号报错、缺参数打印用法。
func TestSubmitSlashBotsApproveAndDeny(t *testing.T) {
	tu := newBotsTUI(t)
	m := tu.callback.(*testCallback).bots
	m.SetApprovalWait(5 * time.Second)

	tu.submit("/bots approve")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "用法: /bots approve") {
		t.Errorf("/bots approve without id did not print usage:\n%s", joined)
	}

	got := make(chan permission.Decision, 1)
	go func() {
		got <- m.Ask(context.Background(), "ibot:coder",
			permission.Action{Tool: "bash", Command: "go test ./..."},
			permission.CheckResult{Decision: permission.DecisionAsk, Prompt: "run the test suite"})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(m.Pending()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("approval never became pending")
		}
		time.Sleep(5 * time.Millisecond)
	}

	tu.submit("/bots")
	joined = strings.Join(messagesText(tu), "\n")
	for _, want := range []string{"待审批 1 条", "coder", "go test ./...", "/bots approve"} {
		if !strings.Contains(joined, want) {
			t.Errorf("/bots panel missing %q:\n%s", want, joined)
		}
	}

	tu.submit("/bots deny 999999")
	if joined := strings.Join(messagesText(tu), "\n"); !strings.Contains(joined, "没有编号为 999999") {
		t.Errorf("deny with an unknown id did not say so:\n%s", joined)
	}

	tu.submit("/bots approve all")
	if joined := strings.Join(messagesText(tu), "\n"); !strings.Contains(joined, "已对 1 条待审批请求执行 approve") {
		t.Errorf("/bots approve all produced no confirmation:\n%s", joined)
	}
	select {
	case d := <-got:
		if d != permission.DecisionAllow {
			t.Fatalf("decision = %v, want allow", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("approval did not reach the waiting run")
	}
}

// TestSubmitSlashBotsAnswer：bot 挂起的提问在 /bots 面板里可见（含选项），
// /bots answer 把选项交回等待中的轮次；缺参数、未知编号、越界选项都给出
// 看得懂的提示，而不是静默吞掉。
func TestSubmitSlashBotsAnswer(t *testing.T) {
	tu := newBotsTUI(t)
	m := tu.callback.(*testCallback).bots
	m.SetQuestionWait(5 * time.Second)

	tu.submit("/bots answer")
	if joined := strings.Join(messagesText(tu), "\n"); !strings.Contains(joined, "用法: /bots answer") {
		t.Errorf("/bots answer without args did not print usage:\n%s", joined)
	}

	got := make(chan int, 1)
	go func() {
		idx, err := m.AskUser(context.Background(), "coder", "用哪个目录？", []string{"src", "test"})
		if err != nil {
			got <- -1
			return
		}
		got <- idx
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(m.PendingQuestions()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("question never became pending")
		}
		time.Sleep(5 * time.Millisecond)
	}

	tu.submit("/bots")
	joined := strings.Join(messagesText(tu), "\n")
	for _, want := range []string{"待回答 1 条", "用哪个目录", "1. src", "2. test", "/bots answer"} {
		if !strings.Contains(joined, want) {
			t.Errorf("/bots panel missing %q:\n%s", want, joined)
		}
	}

	tu.submit("/bots answer 999999 1")
	if joined := strings.Join(messagesText(tu), "\n"); !strings.Contains(joined, "没有编号为 999999") {
		t.Errorf("answer with an unknown id did not say so:\n%s", joined)
	}

	short := botPendingShort(m.PendingQuestions()[0].ID)
	tu.submit("/bots answer " + short + " 9")
	if joined := strings.Join(messagesText(tu), "\n"); !strings.Contains(joined, "回答失败") {
		t.Errorf("answer with an out-of-range option did not report a failure:\n%s", joined)
	}

	tu.submit("/bots answer " + short + " 2")
	if joined := strings.Join(messagesText(tu), "\n"); !strings.Contains(joined, "已回答") {
		t.Errorf("/bots answer produced no confirmation:\n%s", joined)
	}
	select {
	case idx := <-got:
		if idx != 1 {
			t.Fatalf("AskUser got option index %d, want 1（面板序号 2 = 内部下标 1）", idx)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("answer did not reach the waiting round")
	}
}

// TestSubmitSlashBotsStart：stop 不是单行道，start 把小队重建起来。
func TestSubmitSlashBotsStart(t *testing.T) {
	tu := newBotsTUI(t)
	tu.submit("/bots stop")
	tu.submit("/bots start")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "已重建 3 个 iBot") {
		t.Errorf("/bots start produced no confirmation:\n%s", joined)
	}
	for _, st := range tu.callback.(*testCallback).bots.Status() {
		if st.Status != "idle" {
			t.Errorf("bot %s = %q after start", st.Name, st.Status)
		}
	}
}

// TestSubmitSlashBotsTranscriptInterruptReset：QBot 式回放/中断/新对话。
func TestSubmitSlashBotsTranscriptInterruptReset(t *testing.T) {
	tu := newBotsTUI(t)
	tu.submit("/bots transcript coder")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "@coder 对话记录") || !strings.Contains(joined, "暂无") {
		t.Errorf("/bots transcript on a fresh bot did not render an empty log:\n%s", joined)
	}

	tu.submit("/bots reset coder")
	joined = strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "已重置 @coder") {
		t.Errorf("/bots reset produced no confirmation:\n%s", joined)
	}

	tu.submit("/bots reset ghost")
	joined = strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "重置失败") {
		t.Errorf("/bots reset on an unknown bot produced no error:\n%s", joined)
	}

	tu.submit("/bots interrupt coder")
	joined = strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "中断失败") {
		t.Errorf("/bots interrupt on an idle bot produced no error:\n%s", joined)
	}
}

// TestSlashBotsInHelpAndDefs：/bots 进 slashDefs（补全 + /help 覆盖）。
func TestSlashBotsInHelpAndDefs(t *testing.T) {
	tu := newTestTUI()
	tu.submit("/help")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "/bots") {
		t.Errorf("/help does not list /bots:\n%s", joined)
	}
	// 前缀补全：/bo → /bots。
	got, ok := tu.completeSlashCommand("/bo")
	if !ok || got != "/bots" {
		t.Errorf("complete /bo = %q ok=%v, want /bots", got, ok)
	}
}

// TestFormatBotNextWake：剩余时间人性化渲染，到期/过去的钳到「已到期」。
func TestFormatBotNextWake(t *testing.T) {
	if got := formatBotNextWake(time.Now().Add(-time.Minute)); got != "已到期" {
		t.Errorf("past next wake = %q, want 已到期", got)
	}
	s := formatBotNextWake(time.Now().Add(90 * time.Second))
	if !strings.Contains(s, "后") || s == "已到期" {
		t.Errorf("future next wake = %q, want a remaining-time rendering", s)
	}
}

// forgeDocTUI 是 fake 模型产出的 bot 定义样本（/bots create 的生成结果）。
const forgeDocTUI = `---
name: forge-bot
description: 专门写单元测试
---

你是一名测试工程师，收到任务后为指定函数编写表驱动单元测试。
`

// forgeBotRunner 对 ibot-forge 生成器回放定义文档，其余照旧回 "ok"。
type forgeBotRunner struct{}

func (forgeBotRunner) Run(ctx context.Context, def *agent.AgentDef, input string) (string, int, error) {
	if def.Name == "ibot-forge" {
		return forgeDocTUI, 1, nil
	}
	return "ok", 1, nil
}

// TestSubmitSlashBotsCreate：/bots create 异步生成 bot 定义并入群；
// 生成期间 UI 先给"正在生成"回执，完成后追加"已建好"回执。
// HOME 隔离：定义文件默认写 ~/.icode/ibots，绝不碰真实用户目录。
func TestSubmitSlashBotsCreate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	tu := newBotsTUIWithRunner(t, forgeBotRunner{})
	tu.submit("/bots create 一个专门写单元测试的 bot")
	joined := strings.Join(messagesText(tu), "\n")
	if !strings.Contains(joined, "正在用主模型") {
		t.Errorf("no forging notice before the async result:\n%s", joined)
	}

	// 异步回执：轮询直到"已建好"出现（生成是后台 goroutine）。
	deadline := time.Now().Add(5 * time.Second)
	for {
		joined = strings.Join(messagesText(tu), "\n")
		if strings.Contains(joined, "@forge-bot 已由 AI 建好并入群") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("/bots create never confirmed:\n%s", joined)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 定义文件落在隔离 HOME 的用户级 bot 目录。
	path := filepath.Join(home, ".icode", "ibots", "forge-bot.md")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("definition missing at %s: %v", path, err)
	}
	// 入群后面板可见。
	found := false
	for _, s := range tu.callback.(*testCallback).bots.Status() {
		if s.Name == "forge-bot" {
			found = true
		}
	}
	if !found {
		t.Fatalf("forge-bot not in squad after create: %+v", tu.callback.(*testCallback).bots.Status())
	}
}

// TestSubmitSlashBotsReportHook：主 bot 完成一轮汇报，钩子把汇报写回
// 消息流——tell 回执承诺的「汇总结果会回到这里」兑现。
func TestSubmitSlashBotsReportHook(t *testing.T) {
	tu := newBotsTUI(t)
	m := tu.callback.(*testCallback).bots

	// 首次解析 manager 时注册汇报钩子（幂等：单例指针判定）。
	tu.submit("/bots")
	if tu.hooksFor != m {
		t.Fatalf("report hook not registered on first /bots: %v != %v", tu.hooksFor, m)
	}

	// 派活给主 bot：fakeBotRunner 回 "ok"，lead 跑完一轮即产生汇报。
	if _, err := m.TellLeader("整理一下目录结构"); err != nil {
		t.Fatalf("tell: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		joined := strings.Join(messagesText(tu), "\n")
		if strings.Contains(joined, "主 bot ★lead 汇报") && strings.Contains(joined, "ok") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("leader report never reached the message stream:\n%s", joined)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestSubmitSlashBotsCompleteHook：每个 bot 完成一轮都在会话流留一行
// 回执（失败则报错行）——用户不用盯 /bots 面板也能感知群内进度。
func TestSubmitSlashBotsCompleteHook(t *testing.T) {
	tu := newBotsTUI(t)
	m := tu.callback.(*testCallback).bots

	tu.submit("/bots") // 首次解析注册完成钩子
	if err := m.SendTo("coder", "跑一遍单测"); err != nil {
		t.Fatalf("send: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		joined := strings.Join(messagesText(tu), "\n")
		if strings.Contains(joined, "✓ @coder 完成") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("completion receipt never reached the message stream:\n%s", joined)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestSubmitSlashBotsCreateUsage：缺参数打印用法而非静默。
func TestSubmitSlashBotsCreateUsage(t *testing.T) {
	tu := newBotsTUI(t)
	tu.submit("/bots create")
	if joined := strings.Join(messagesText(tu), "\n"); !strings.Contains(joined, "用法: /bots create") {
		t.Errorf("/bots create without a description produced no usage:\n%s", joined)
	}
}
