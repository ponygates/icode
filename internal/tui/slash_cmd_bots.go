package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/core/agent"
	"github.com/ponygates/icode/internal/core/permission"
)

// botsCommand manages the resident iBot squad from the CLI:
//
//	/bots            squad status table (state, tokens, next wake-up,
//	                 pending approvals, recent bus traffic, dropped counter)
//	/bots tell <message>          hand the task to the group leader
//	/bots leader [name]           show or set who leads the group
//	/bots create <description>    AI-forges a new bot definition and adds it
//	/bots add <name|.md>          add a bot to the group (re-enable removed)
//	/bots remove <name>           remove a bot from the group
//	/bots send <name> <message>   deliver a message to one bot
//	/bots wake <prompt>           keyword-broadcast wake-up
//	/bots approve <id|all>        allow a pending tool call (once)
//	/bots always <id>             allow it and stop asking this bot
//	/bots deny <id|all>           reject a pending tool call
//	/bots answer <id> <n>         answer a bot's question with option n (1-based)
//	/bots start                   rebuild the squad after /bots stop
//	/bots stop                    stop every bot
//	/bots interrupt <name>        cancel only that bot's current round
//	/bots reset <name>            new chat: clear memory + turn history
//	/bots transcript <name>       replay the bot's recent turns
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
	case "tell":
		if len(args) < 2 {
			t.add(RoleSystem, "用法: /bots tell <任务>（派给主 bot，由它分解、@委派成员并收汇总）")
			return
		}
		task := strings.Join(args[1:], " ")
		leader, err := m.TellLeader(task)
		if err != nil {
			t.add(RoleError, fmt.Sprintf("派活失败: %v", err))
			return
		}
		t.add(RoleSystem, fmt.Sprintf("✓ 已派给主 bot ★%s：%s\n（它会分解任务并 @ 成员执行，汇总结果会回到这里。）", leader, task))
	case "leader":
		if len(args) < 2 {
			leader := m.Leader()
			if leader == "" {
				t.add(RoleSystem, "群里还没有 bot（先 /bots add 加入成员）。")
				return
			}
			t.add(RoleSystem, fmt.Sprintf("当前主 bot: ★%s（/bots leader <名字> 可改；/bots tell 派活给它。）", leader))
			return
		}
		if err := m.SetLeader(args[1]); err != nil {
			t.add(RoleError, fmt.Sprintf("设置失败: %v", err))
			return
		}
		t.add(RoleSystem, fmt.Sprintf("✓ 主 bot 已设为 ★%s（之后的 /bots tell 都派给它；原主 bot 自动变成普通成员）。", args[1]))
	case "create":
		if len(args) < 2 {
			t.add(RoleSystem, "用法: /bots create <一句话描述>（AI 生成 bot 定义并入群，约需半分钟）")
			return
		}
		desc := strings.Join(args[1:], " ")
		t.add(RoleSystem, fmt.Sprintf("⏳ 正在用主模型把这句话变成一个 bot：%s\n（约需半分钟，建好会自动入群并在这里回执；期间可继续其他操作。）", desc))
		// LLM 生成动辄几十秒，绝不能卡住 UI 线程：后台跑，t.add 线程安全。
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			name, path, err := m.CreateBot(ctx, desc, "")
			if err != nil {
				t.add(RoleError, fmt.Sprintf("AI 帮建失败: %v", err))
				return
			}
			t.add(RoleSystem, fmt.Sprintf("✓ @%s 已由 AI 建好并入群。\n定义: %s\n给它派活: /bots tell；不合意: /bots remove %s 后换个说法重来。", name, path, name))
		}()
	case "add":
		if len(args) < 2 {
			t.add(RoleSystem, "用法: /bots add <bot 名或 .md 路径>（先在 ~/.icode/ibots/ 放定义，或在 bot 市场目录里点名）")
			return
		}
		name, err := m.AddBot(args[1])
		if err != nil {
			t.add(RoleError, fmt.Sprintf("入群失败: %v", err))
			return
		}
		t.add(RoleSystem, fmt.Sprintf("✓ @%s 已入群（当前成员见 /bots；给它派活用 /bots tell）。", name))
	case "remove":
		if len(args) < 2 {
			t.add(RoleSystem, "用法: /bots remove <名字>（把它移出群；定义文件保留，/bots add 可再加回来）")
			return
		}
		if err := m.RemoveBot(args[1]); err != nil {
			t.add(RoleError, fmt.Sprintf("移除失败: %v", err))
			return
		}
		t.add(RoleSystem, fmt.Sprintf("✓ @%s 已移出群（定义文件保留；/bots add %s 可再加回来）。", args[1], args[1]))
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
	case "answer":
		t.botsAnswer(m, args[1:])
	case "interrupt":
		if len(args) < 2 {
			t.add(RoleSystem, "用法: /bots interrupt <名字>")
			return
		}
		if err := m.Interrupt(args[1]); err != nil {
			t.add(RoleError, fmt.Sprintf("中断失败: %v", err))
			return
		}
		t.add(RoleSystem, fmt.Sprintf("✓ 已中断 @%s 当前轮（它的常驻循环继续待命）。", args[1]))
	case "reset":
		if len(args) < 2 {
			t.add(RoleSystem, "用法: /bots reset <名字>（清空该 bot 的跨轮记忆与对话记录，不可恢复）")
			return
		}
		if err := m.Reset(args[1]); err != nil {
			t.add(RoleError, fmt.Sprintf("重置失败: %v", err))
			return
		}
		t.add(RoleSystem, fmt.Sprintf("✓ 已重置 @%s：对话记忆与历史轮次已清空。", args[1]))
	case "transcript":
		if len(args) < 2 {
			t.add(RoleSystem, "用法: /bots transcript <名字>")
			return
		}
		t.add(RoleSystem, t.renderBotTranscript(m, args[1]))
	default:
		t.add(RoleSystem, "用法: /bots [list] | tell <任务> | leader [名字] | create <一句话描述> | add <名|.md> | remove <名字> | send <名字> <消息> | wake <提示词> | approve <id|all> | deny <id|all> | answer <id> <选项序号> | start | stop | interrupt <名字> | reset <名字> | transcript <名字>")
	}
}

// botsAnswer 回答一条 bot 挂起的提问（问答卡）：/bots answer <#编号> <选项序号>。
// 序号按 1 起算，和面板里显示的一致；内部转成 0 基下标。
func (t *TUI) botsAnswer(m *agent.BotManager, args []string) {
	if len(args) < 2 {
		t.add(RoleSystem, "用法: /bots answer <#编号> <选项序号>（待答列表见 /bots）")
		return
	}
	n, err := strconv.Atoi(args[1])
	if err != nil || n < 1 {
		t.add(RoleError, "选项序号必须是从 1 开始的数字。")
		return
	}
	qs := m.PendingQuestions()
	target := ""
	for _, q := range qs {
		if q.ID == args[0] || strings.HasSuffix(q.ID, "-"+args[0]) {
			target = q.ID
			break
		}
	}
	if target == "" {
		t.add(RoleError, fmt.Sprintf("没有编号为 %s 的待答问题（先 /bots 看列表）。", args[0]))
		return
	}
	if err := m.AnswerQuestion(target, n-1); err != nil {
		t.add(RoleError, fmt.Sprintf("回答失败: %v", err))
		return
	}
	t.add(RoleSystem, fmt.Sprintf("✓ 已回答 %s：选项 %d。", args[0], n))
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
// hop (nil callback, nil engine). First non-nil resolution also registers the
// leader-report and per-round completion hooks — a finished /bots tell round
// drops its summary into the conversation and every bot round leaves a one-line
// receipt (engine.Bots() is a singleton, pointer equality makes the
// registration idempotent).
func (t *TUI) botManager() *agent.BotManager {
	if t.callback == nil {
		return nil
	}
	m := t.callback.BotManager()
	if m == nil {
		return nil
	}
	t.mu.Lock()
	registered := t.hooksFor == m
	t.hooksFor = m
	t.mu.Unlock()
	if !registered {
		m.SetReportHook(func(r agent.BotReport) {
			t.add(RoleSystem, fmt.Sprintf("📋 主 bot ★%s 汇报:\n%s", r.Bot, r.Text))
		})
		m.SetCompleteHook(func(ev agent.BotEvent) {
			if ev.ErrMsg != "" {
				t.add(RoleError, fmt.Sprintf("⚠ @%s 本轮失败: %s", ev.Name, ev.ErrMsg))
				return
			}
			t.add(RoleSystem, fmt.Sprintf("✓ @%s 完成（%s）", ev.Name, humanTokens(ev.Tokens)))
		})
	}
	return m
}

// humanTokens renders a token count compactly (1234 → "1.2k tokens").
func humanTokens(n int) string {
	if n < 1000 {
		return fmt.Sprintf("%d tokens", n)
	}
	return fmt.Sprintf("%.1fk tokens", float64(n)/1000)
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
	leader := m.Leader()
	for _, s := range st {
		state := s.Status
		switch state {
		case "working":
			state = t.paint("yellow", "working")
		case "stopped":
			state = t.paint("dim", "stopped")
		}
		name := s.Name
		if s.Name == leader {
			// 主 bot 加星与角色说明——它是 /bots tell 的受命者。
			name = "★" + s.Name
		}
		line := fmt.Sprintf("  %-10s %-8s %s", name, state, s.Identity)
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
		if s.Model != "" {
			line += t.paint("dim", "  · "+s.Model)
		}
		if s.Queued > 0 {
			line += t.paint("dim", fmt.Sprintf("  · 排队 %d", s.Queued))
		}
		b.WriteString(line + "\n")
		if s.Current != "" {
			b.WriteString(t.paint("dim", "             ↳ "+botClip(s.Current, 72)) + "\n")
		}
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
	// 待回答：bot 卡在问答卡上等用户拍板——和审批一样必须排在最显眼的位置，
	// 否则用户只会看到"这个 bot 怎么不动了"。
	if qs := m.PendingQuestions(); len(qs) > 0 {
		b.WriteString(t.paint("yellow", fmt.Sprintf("\n❓ 待回答 %d 条（bot 正等你拍板）：", len(qs))) + "\n")
		for _, q := range qs {
			b.WriteString(fmt.Sprintf("  #%s  %-10s %s\n", botPendingShort(q.ID), q.Bot, botClip(q.Question, 80)))
			for i, opt := range q.Options {
				b.WriteString(t.paint("dim", fmt.Sprintf("         %d. %s", i+1, botClip(opt, 76))) + "\n")
			}
		}
		b.WriteString(t.paint("dim", "  回答: /bots answer <#编号> <选项序号>\n"))
	}
	// 最近总线消息之后给一行"怎么用"的提示：新用户面对一排 bot 时
	// 最常见的困惑是"我该找谁"。答案是：找主 bot。
	if leader != "" {
		b.WriteString(t.paint("dim", fmt.Sprintf("\n主 bot ★%s 负责派活收汇总——直接 /bots tell <任务>；换主: /bots leader <名字>。", leader)) + "\n")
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

// renderBotTranscript replays a bot's recent turns newest-first. Activity is
// shown as a step count; input/output are clipped so one long answer cannot
// flood the terminal scrollback.
func (t *TUI) renderBotTranscript(m *agent.BotManager, name string) string {
	turns, err := m.Transcript(name)
	if err != nil {
		return fmt.Sprintf("读取对话记录失败: %v", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "@%s 对话记录（最近 %d 轮）:\n", name, len(turns))
	if len(turns) == 0 {
		b.WriteString("  （暂无。给它发消息：/bots send " + name + " <内容>）\n")
		return b.String()
	}
	statusLabel := map[string]string{
		"running": "进行中", "done": "完成", "error": "出错",
		"interrupted": "已中断", "budget": "预算用尽",
	}
	start := len(turns) - 5
	if start < 0 {
		start = 0
	}
	for i := len(turns) - 1; i >= start; i-- {
		turn := turns[i]
		status := statusLabel[turn.Status]
		if status == "" {
			status = turn.Status
		}
		from := turn.From
		if from == "log" {
			from = "历史"
		}
		fmt.Fprintf(&b, "\n  #%s %s  %s  %s", turn.ID, turn.Started.Format("15:04:05"), status, from)
		if turn.Tokens > 0 {
			fmt.Fprintf(&b, "  %d tokens", turn.Tokens)
		}
		b.WriteString("\n")
		if turn.Input != "" {
			b.WriteString("    你: " + botClip(turn.Input, 100) + "\n")
		}
		if len(turn.Activity) > 0 {
			b.WriteString(t.paint("dim", fmt.Sprintf("    过程: %d 步 · %s", len(turn.Activity), botClip(turn.Activity[len(turn.Activity)-1], 80))) + "\n")
		}
		if turn.Output != "" {
			b.WriteString("    @ " + botClip(turn.Output, 200) + "\n")
		}
	}
	return b.String()
}

func botClip(s string, max int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	r := []rune(s)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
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
