package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/core/agent"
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
	t.Helper()
	m := agent.NewBotManager(fakeBotRunner{})
	m.RegisterDefaults()
	tu := newTestTUI()
	tu.callback = &testCallback{bots: m}
	return tu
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
