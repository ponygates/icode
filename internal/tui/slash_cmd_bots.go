package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/core/agent"
)

// botsCommand manages the resident iBot squad from the CLI:
//
//	/bots            squad status table (state, tokens, next wake-up,
//	                 recent bus traffic, dropped counter)
//	/bots send <name> <message>   deliver a message to one bot
//	/bots wake <prompt>           keyword-broadcast wake-up
//	/bots stop                    stop every bot (process-exit path)
//
// The manager itself lives in the conversation engine (lazy, shared with
// /api/bots); the TUI only renders and forwards.
func (t *TUI) botsCommand(args []string) {
	m := t.botManager()
	if m == nil {
		t.add(RoleSystem, "引擎未初始化（iBot 需要运行中的引擎。请先配置 API 密钥：icode auth set）")
		return
	}
	sub := ""
	if len(args) > 0 {
		sub = strings.ToLower(args[0])
	}
	switch sub {
	case "", "list":
		t.add(RoleSystem, t.renderBotsPanel(m))
	case "send":
		if len(args) < 3 {
			t.add(RoleSystem, "用法: /bots send <名字> <消息>")
			return
		}
		name := args[1]
		msg := strings.Join(args[2:], " ")
		if err := m.SendTo(name, msg); err != nil {
			t.add(RoleError, fmt.Sprintf("发送失败: %v", err))
			return
		}
		t.add(RoleSystem, fmt.Sprintf("✓ 已投递给 %s：%s\n（产出可在 /bots 状态表查看，或等它 @ 同伴。）", name, msg))
	case "wake":
		if len(args) < 2 {
			t.add(RoleSystem, "用法: /bots wake <提示词>")
			return
		}
		prompt := strings.Join(args[1:], " ")
		hit := m.WakeMatching(prompt)
		if len(hit) == 0 {
			t.add(RoleSystem, "没有 bot 的唤醒词命中该提示词（bot 定义里的 wake_keywords 决定命中；直发用 /bots send）。")
			return
		}
		t.add(RoleSystem, fmt.Sprintf("✓ 已唤醒: %s", strings.Join(hit, ", ")))
	case "stop":
		m.StopAll()
		t.add(RoleSystem, "✓ 已停止全部 iBot（含定时唤醒循环）。")
	default:
		t.add(RoleSystem, "用法: /bots [list] | send <名字> <消息> | wake <提示词> | stop")
	}
}

// botManager resolves the squad manager from the callback; nil-safe on every
// hop (nil callback, nil engine).
func (t *TUI) botManager() *agent.BotManager {
	if t.callback == nil {
		return nil
	}
	return t.callback.BotManager()
}

// renderBotsPanel formats the squad status table: one row per bot (state,
// tokens, rounds, schedule), then recent bus traffic and the dropped counter
// (a non-zero dropped count is the visible symptom of a runaway bot).
func (t *TUI) renderBotsPanel(m *agent.BotManager) string {
	var b strings.Builder
	b.WriteString("iBot 常驻小队:\n")
	st := m.Status()
	if len(st) == 0 {
		b.WriteString("  （无。默认阵容在引擎初始化时注册；自定义 bot 放 ~/.icode/ibots/*.md）\n")
		return b.String()
	}
	for _, s := range st {
		state := s.Status
		switch state {
		case "working":
			state = t.paint("yellow", "working")
		case "stopped":
			state = t.paint("dim", "stopped")
		}
		line := fmt.Sprintf("  %-10s %-8s %s", s.Name, state, s.Identity)
		if s.Schedule != "" {
			line += t.paint("dim", fmt.Sprintf("  ⏰ %s", s.Schedule))
			if !s.NextWake.IsZero() {
				line += t.paint("dim", "（下次 "+formatBotNextWake(s.NextWake)+"）")
			}
		}
		b.WriteString(line + "\n")
		if s.Rounds > 0 {
			b.WriteString(t.paint("dim", fmt.Sprintf("             轮次 %d · tokens %d", s.Rounds, s.TokensTotal)) + "\n")
		}
	}
	if dropped := m.Bus().Dropped(); dropped > 0 {
		b.WriteString(t.paint("red", fmt.Sprintf("\n⚠ 总线已丢弃 %d 条消息（投递箱满——检查是否有 bot 失控刷消息）", dropped)))
	}
	if hist := m.Bus().History(); len(hist) > 0 {
		b.WriteString("\n最近总线消息:\n")
		start := len(hist) - 5
		if start < 0 {
			start = 0
		}
		for _, msg := range hist[start:] {
			content := strings.ReplaceAll(msg.Content, "\n", " ")
			if len([]rune(content)) > 40 {
				content = string([]rune(content)[:40]) + "…"
			}
			b.WriteString(t.paint("dim", fmt.Sprintf("  %s → %s: %s", msg.From, msg.To, content)) + "\n")
		}
	}
	return b.String()
}

// formatBotNextWake renders a human-friendly remaining time, clamped at 0 so
// a due-but-not-yet-fired wake shows "due" instead of a negative duration.
func formatBotNextWake(next time.Time) string {
	d := time.Until(next)
	if d <= 0 {
		return "已到期"
	}
	return d.Round(time.Second).String() + " 后"
}
