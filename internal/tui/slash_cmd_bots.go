package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/core/agent"
	"github.com/ponygates/icode/internal/core/permission"
)

// botsCommand manages the resident iBot squad from the CLI:
//
//	/bots            squad status table (state, tokens, next wake-up,
//	                 pending approvals, recent bus traffic, dropped counter)
//	/bots send <name> <message>   deliver a message to one bot
//	/bots wake <prompt>           keyword-broadcast wake-up
//	/bots approve <id|all>        allow a pending tool call (once)
//	/bots always <id>             allow it and stop asking this bot
//	/bots deny <id|all>           reject a pending tool call
//	/bots start                   rebuild the squad after /bots stop
//	/bots stop                    stop every bot
//
// The manager itself lives in the conversation engine (shared with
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
		t.add(RoleSystem, "✓ 已停止全部 iBot（含定时唤醒循环）。用 /bots start 重新拉起。")
	case "start":
		n := m.RestartAll()
		t.add(RoleSystem, fmt.Sprintf("✓ 已重建 %d 个 iBot。", n))
	case "approve", "always", "deny":
		t.botsResolve(m, sub, args[1:])
	default:
		t.add(RoleSystem, "用法: /bots [list] | send <名字> <消息> | wake <提示词> | approve <id|all> | deny <id|all> | start | stop")
	}
}

// botsResolve 裁决待审批：approve 放行一次、always 本会话不再问、deny 拒绝。
// 目标可以是单个 id，或 all（全部待审批）。
func (t *TUI) botsResolve(m *agent.BotManager, action string, args []string) {
	if len(args) < 1 {
		t.add(RoleSystem, "用法: /bots "+action+" <id|all>（待审批列表见 /bots）")
		return
	}
	decision := permission.DecisionAllow
	switch action {
	case "always":
		decision = permission.DecisionAllowAll
	case "deny":
		decision = permission.DecisionDeny
	}
	pending := m.Pending()
	if strings.EqualFold(args[0], "all") {
		if len(pending) == 0 {
			t.add(RoleSystem, "没有待审批的请求。")
			return
		}
		for _, p := range pending {
			_ = m.Resolve(p.ID, decision)
		}
		t.add(RoleSystem, fmt.Sprintf("✓ 已对 %d 条待审批请求执行 %s。", len(pending), map[permission.Decision]string{permission.DecisionAllow: "approve", permission.DecisionAllowAll: "always", permission.DecisionDeny: "deny"}[decision]))
		return
	}
	// 允许只输 id 的尾巴（botask-…-3 → "3"）：完整 id 太长不好敲。
	target := ""
	for _, p := range pending {
		if p.ID == args[0] || strings.HasSuffix(p.ID, "-"+args[0]) {
			target = p.ID
			break
		}
	}
	if target == "" {
		t.add(RoleError, fmt.Sprintf("没有编号为 %s 的待审批请求（先 /bots 看列表）。", args[0]))
		return
	}
	if err := m.Resolve(target, decision); err != nil {
		t.add(RoleError, fmt.Sprintf("裁决失败: %v", err))
		return
	}
	t.add(RoleSystem, fmt.Sprintf("✓ 已执行 %s %s。", action, args[0]))
}

// botPendingShort 取 id 的最后一段数字，方便用户在 /bots approve 里引用。
func botPendingShort(id string) string {
	if i := strings.LastIndexByte(id, '-'); i >= 0 {
		return id[i+1:]
	}
	return id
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
		if s.DailyBudget > 0 {
			line += t.paint("dim", fmt.Sprintf("  预算 %s/%s", formatBotTokens(s.TokensToday), formatBotTokens(s.DailyBudget)))
		}
		if s.Branch != "" {
			line += t.paint("dim", fmt.Sprintf("  ⎇ %s", s.Branch))
		}
		b.WriteString(line + "\n")
		if s.Rounds > 0 {
			b.WriteString(t.paint("dim", fmt.Sprintf("             轮次 %d · tokens %d", s.Rounds, s.TokensTotal)) + "\n")
		}
	}
	// 待审批：bot 卡在这里等人，必须排在最显眼的位置。
	if pending := m.Pending(); len(pending) > 0 {
		b.WriteString(t.paint("yellow", fmt.Sprintf("\n⏸ 待审批 %d 条（bot 正挂起等待）：", len(pending))) + "\n")
		for _, p := range pending {
			what := p.Tool
			if p.Command != "" {
				what += " " + p.Command
			}
			if r := []rune(what); len(r) > 70 {
				what = string(r[:70]) + "…"
			}
			b.WriteString(fmt.Sprintf("  #%s  %-10s %s\n", botPendingShort(p.ID), p.Bot, what))
			if p.Prompt != "" {
				b.WriteString(t.paint("dim", "         "+strings.ReplaceAll(p.Prompt, "\n", " ")+"\n"))
			}
		}
		b.WriteString(t.paint("dim", "  批准: /bots approve <#编号|all> · 本会话不再问: /bots always <#编号> · 拒绝: /bots deny <#编号|all>\n"))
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

// formatBotTokens renders a token count compactly (1.2M / 340K).
func formatBotTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%dK", n/1_000)
	default:
		return fmt.Sprint(n)
	}
}
