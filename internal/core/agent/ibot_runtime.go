// Package agent — iBot 运行时补全：审批回路、重启、跨轮记忆与落盘。
//
// 这些是把"会收消息的一次性子代理"变成"常驻 bot"所需的最后一截：
//   - 审批：门禁说"需确认"时挂起等人（Ask / Resolve / Pending），
//     超时或小队停止则按拒绝收场——bot 绝不自己给自己放行；
//   - 重启：StopAll 之后用留档的定义重建小队（RestartAll）；
//   - 记忆：最近若干轮作为对话前缀续跑（remember），可选落盘
//     （EnableLog）以便跨进程恢复；
//   - 通知：每轮结束、每次挂起审批都回调宿主（BotEvent / PendingApproval）。
package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ponygates/icode/internal/core/permission"
	"github.com/ponygates/icode/internal/types"
)

// ── 审批回路 ──────────────────────────────────────────────────────

// botApprovalWait 是一次审批请求的默认等待上限。到点按拒绝处理并让
// bot 继续（它会在回报里写明"等待批准超时"）——挂死一整夜既费不了
// 钱，也永远等不到结果，不如把情况报出来。
const botApprovalWait = time.Hour

// PendingApproval 是一条等待用户裁决的工具调用。
type PendingApproval struct {
	ID        string    `json:"id"`
	Bot       string    `json:"bot"`
	Tool      string    `json:"tool"`
	Command   string    `json:"command,omitempty"`
	Prompt    string    `json:"prompt"`
	Severity  string    `json:"severity,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// pendingApproval 在对外快照之外多带一个裁决通道。
type pendingApproval struct {
	PendingApproval
	ch chan permission.Decision
}

// resolve 投递一次裁决；通道带缓冲且只投一次，不阻塞、不重复。
func (p *pendingApproval) resolve(d permission.Decision) {
	select {
	case p.ch <- d:
	default:
	}
}

// Ask 实现 Runner 的 AskHandler：把 bot 的一次"需确认"登记为待审批，
// 等用户裁决。只认 bot 自己的会话（ibot:<name>）——别的会话一律拒绝，
// 这条通道不是给一次性子代理开的。
func (m *BotManager) Ask(ctx context.Context, sessionID string, act permission.Action, res permission.CheckResult) permission.Decision {
	name := strings.TrimPrefix(sessionID, botSessionPrefix)
	if name == "" || name == sessionID {
		return permission.DecisionDeny
	}
	m.mu.Lock()
	if _, ok := m.bots[name]; !ok {
		m.mu.Unlock()
		return permission.DecisionDeny
	}
	m.seq++
	item := &pendingApproval{
		PendingApproval: PendingApproval{
			ID:        fmt.Sprintf("botask-%d-%d", time.Now().UnixNano(), m.seq),
			Bot:       name,
			Tool:      act.Tool,
			Command:   act.Command,
			Prompt:    res.Prompt,
			Severity:  res.Severity,
			CreatedAt: time.Now(),
		},
		ch: make(chan permission.Decision, 1),
	}
	m.pending[item.ID] = item
	wait := m.approvalWait
	hook := m.onAsk
	m.mu.Unlock()
	if wait <= 0 {
		wait = botApprovalWait
	}
	if hook != nil {
		hook(item.PendingApproval)
	}
	defer func() {
		m.mu.Lock()
		delete(m.pending, item.ID)
		m.mu.Unlock()
	}()

	if wait < 0 {
		// 负值 = 一直等（直到用户裁决或 run 被取消）。
		select {
		case d := <-item.ch:
			return d
		case <-ctx.Done():
			return permission.DecisionDeny
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case d := <-item.ch:
		return d
	case <-timer.C:
		return permission.DecisionDeny
	case <-ctx.Done():
		return permission.DecisionDeny
	}
}

// Resolve 裁决一条待审批：DecisionAllow 放行这一次，DecisionAllowAll
// 本会话之后同类调用不再问，其余按拒绝。
func (m *BotManager) Resolve(id string, d permission.Decision) error {
	m.mu.Lock()
	item, ok := m.pending[id]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("approval %q not found（可能已超时或已裁决）", id)
	}
	item.resolve(d)
	return nil
}

// Pending 返回全部待审批快照（按发起时间）。
func (m *BotManager) Pending() []PendingApproval {
	m.mu.Lock()
	out := make([]PendingApproval, 0, len(m.pending))
	for _, p := range m.pending {
		out = append(out, p.PendingApproval)
	}
	m.mu.Unlock()
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].CreatedAt.Before(out[j-1].CreatedAt); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// SetApprovalWait 覆盖审批等待上限（测试用；<0 = 一直等）。
func (m *BotManager) SetApprovalWait(d time.Duration) {
	m.mu.Lock()
	m.approvalWait = d
	m.mu.Unlock()
}

// ── 宿主回调 ──────────────────────────────────────────────────────

// BotEvent 是一轮 bot 执行的收尾通知。
type BotEvent struct {
	Name   string
	Output string
	ErrMsg string
	Tokens int
}

// SetCompleteHook 登记每轮结束的回调（通知栏用）。传 nil 清除。
func (m *BotManager) SetCompleteHook(fn func(BotEvent)) {
	m.mu.Lock()
	m.onDone = fn
	m.mu.Unlock()
}

// SetAskHook 登记新审批请求的回调（提醒用户来批）。传 nil 清除。
func (m *BotManager) SetAskHook(fn func(PendingApproval)) {
	m.mu.Lock()
	m.onAsk = fn
	m.mu.Unlock()
}

// notify 在 bot goroutine 里同步调用完成回调。回调 panic 不能杀死事件
// 循环——它发生在 handle 的正常路径上，不在 recover 之前。
func (m *BotManager) notify(ev BotEvent) {
	m.mu.Lock()
	fn := m.onDone
	m.mu.Unlock()
	if fn == nil {
		return
	}
	defer func() { _ = recover() }()
	fn(ev)
}

// DisableWorktrees 让 isolation=worktree 的 bot 不再建隔离工作区。
// **仅供测试**：用假执行器跑 RegisterDefaults 时，内置 coder 会真的给
// 当前仓库建一份 worktree。生产代码不要调用——隔离失败必须显式报错，
// 而不是靠这个开关悄悄放行。
func (m *BotManager) DisableWorktrees() {
	m.mu.Lock()
	m.noWorktree = true
	m.mu.Unlock()
}

func (m *BotManager) worktreesDisabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.noWorktree
}

// ── 重启 ──────────────────────────────────────────────────────────

// RestartAll 重建已停止的 bot（StopAll 的逆操作），返回重建个数。正在
// 运行的 bot 不受影响。跨轮记忆随定义一起带过去，所以重启后的 bot
// 仍然知道自己之前在做什么。
func (m *BotManager) RestartAll() int {
	m.mu.Lock()
	restarted := 0
	now := time.Now()
	for name, old := range m.bots {
		old.mu.Lock()
		stopped := old.status == "stopped"
		old.mu.Unlock()
		if !stopped {
			continue
		}
		def := m.defs[name]
		if def == nil {
			continue
		}
		nb := newIBot(m, def, m.runner, m.bus)
		nb.hist = append([]types.Message(nil), old.hist...)
		nb.turns = append([]BotTurn(nil), old.turns...)
		nb.lastKW, nb.lastKWAt = old.lastKW, old.lastKWAt
		nb.day, nb.tokensDay = old.day, old.tokensDay
		nb.tokens, nb.rounds = old.tokens, old.rounds
		nb.lastOut = old.lastOut
		if def.Schedule != "" {
			nb.initSchedule(now)
		}
		m.bots[name] = nb
		m.attachLogLocked(nb)
		nb.Start()
		restarted++
	}
	m.mu.Unlock()
	m.Start() // 唤醒循环是幂等的；StopAll 之后它已停。
	return restarted
}

// ── 跨轮记忆 ──────────────────────────────────────────────────────

// 记忆上限按"轮数 + 字符数"双约束，从最老的一轮开始丢。单条消息再
// 截一刀，防止某轮贴进一个巨型 diff 把后面所有轮次挤没。
const (
	botHistRounds = 6
	botHistChars  = 24_000
	botMsgClip    = 8_000
)

// remember 把一轮的输入/输出追加进跨轮记忆（调用后由 run 落盘）。
func (b *IBot) remember(prompt, out string) {
	out = clipRunes(strings.TrimSpace(out), botMsgClip)
	if out == "" {
		return
	}
	prompt = clipRunes(prompt, botMsgClip)
	b.mu.Lock()
	b.hist = append(b.hist,
		types.Message{Role: types.RoleUser, Content: prompt},
		types.Message{Role: types.RoleAssistant, Content: out},
	)
	for len(b.hist) > 2*botHistRounds || histChars(b.hist) > botHistChars {
		if len(b.hist) < 2 {
			break
		}
		b.hist = b.hist[2:]
	}
	path := b.logPath
	b.mu.Unlock()
	if path != "" {
		appendBotLog(path, prompt, out)
	}
}

func histChars(msgs []types.Message) int {
	n := 0
	for i := range msgs {
		n += len(msgs[i].Content)
	}
	return n
}

func clipRunes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "\n…(截断)"
}

// tokensTodayLocked 返回当日已用 token，必要时先滚动到今天。调用方持 mu。
func (b *IBot) tokensTodayLocked(now time.Time) int {
	day := now.Format("2006-01-02")
	if b.day != day {
		b.day, b.tokensDay = day, 0
	}
	return b.tokensDay
}

func (b *IBot) addTokensDayLocked(n int) {
	b.tokensTodayLocked(time.Now())
	b.tokensDay += n
}

// ── 落盘 ──────────────────────────────────────────────────────────

// botLogRecord 是落盘的一行：一轮的输入与输出。
type botLogRecord struct {
	Time string `json:"time"`
	In   string `json:"in"`
	Out  string `json:"out"`
}

// botLogKeep / botLogTrimTo 控制单个日志文件的体量：超过 Keep 条就
// 重写只留最后的 TrimTo 条。
const (
	botLogKeep   = 400
	botLogTrimTo = 200
)

// EnableLog 打开轮次落盘：目录 ~/.icode/ibot-logs/<name>.jsonl。已注册
// 的 bot 立即接上并从磁盘恢复最近的记忆，之后注册的在 Register 时接。
func (m *BotManager) EnableLog() {
	dir := defaultBotLogDir()
	if dir == "" {
		return
	}
	m.mu.Lock()
	m.logDir = dir
	for _, b := range m.bots {
		m.attachLogLocked(b)
	}
	w := m.watcher
	m.mu.Unlock()
	if w != nil {
		w.addSkip(dir)
	}
}

// SetLogDir 是 EnableLog 的可定制目录版本（测试用）。
func (m *BotManager) SetLogDir(dir string) {
	m.mu.Lock()
	m.logDir = dir
	for _, b := range m.bots {
		m.attachLogLocked(b)
	}
	w := m.watcher
	m.mu.Unlock()
	// 日志目录若落在项目根里，必须排除在文件监听之外——否则 bot 每写
	// 一轮日志就把自己唤醒（见 ibot_watch.go 的自激说明）。
	if w != nil {
		w.addSkip(dir)
	}
}

func defaultBotLogDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".icode", "ibot-logs")
}

// attachLogLocked 给 bot 指定日志文件；还没有记忆的 bot 从磁盘恢复最近
// 几轮。调用方持 mu。
func (m *BotManager) attachLogLocked(b *IBot) {
	if m.logDir == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logPath = filepath.Join(m.logDir, b.def.Agent.Name+".jsonl")
	if len(b.hist) == 0 {
		b.hist = loadBotLog(b.logPath, botHistRounds)
	}
	if len(b.turns) == 0 {
		b.turns = loadBotTurns(b.logPath, botTranscriptTurns)
	}
}

// loadBotLog 读取日志最后 rounds 轮，还原成对话前缀。
func loadBotLog(path string, rounds int) []types.Message {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var recs []botLogRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var r botLogRecord
		if json.Unmarshal(sc.Bytes(), &r) == nil && strings.TrimSpace(r.Out) != "" {
			recs = append(recs, r)
		}
	}
	if len(recs) > rounds {
		recs = recs[len(recs)-rounds:]
	}
	var out []types.Message
	for _, r := range recs {
		out = append(out,
			types.Message{Role: types.RoleUser, Content: r.In},
			types.Message{Role: types.RoleAssistant, Content: r.Out},
		)
	}
	return out
}

// loadBotTurns reconstructs the panel transcript from the JSONL log. Activity
// is not persisted (it is high-volume and runtime-only), but inputs/outputs
// and timestamps are enough to keep the chat history across restarts.
func loadBotTurns(path string, limit int) []BotTurn {
	recs := readBotLog(path)
	if len(recs) > limit {
		recs = recs[len(recs)-limit:]
	}
	out := make([]BotTurn, 0, len(recs))
	for i, r := range recs {
		if strings.TrimSpace(r.Out) == "" {
			continue
		}
		started, err := time.Parse(time.RFC3339, r.Time)
		if err != nil {
			started = time.Time{}
		}
		out = append(out, BotTurn{
			ID:      fmt.Sprintf("log-%d-%d", i, started.UnixNano()),
			From:    "log",
			Type:    "user",
			Input:   clipRunes(strings.TrimSpace(r.In), botMsgClip),
			Output:  clipRunes(strings.TrimSpace(r.Out), botMsgClip),
			Status:  "done",
			Started: started,
			Ended:   started,
		})
	}
	return out
}

// truncateBotLog clears a bot's persisted conversation on Reset. The file is
// kept (mode/permissions preserved) so appendBotLog can continue with one
// OpenFile call.
func truncateBotLog(path string) {
	if path == "" {
		return
	}
	if err := os.Truncate(path, 0); err != nil {
		if os.IsNotExist(err) {
			return
		}
		_ = os.Remove(path)
	}
}

// appendBotLog 追加一行；文件超过 botLogKeep 条时压缩到 botLogTrimTo 条。
func appendBotLog(path, in, out string) {
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	line, err := json.Marshal(botLogRecord{Time: time.Now().Format(time.RFC3339), In: in, Out: out})
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, werr := f.Write(append(line, '\n'))
	_ = f.Close()
	if werr != nil || countLines(path) <= botLogKeep {
		return
	}
	// 压缩：读全量、留尾部、原子替换。
	recs := readBotLog(path)
	if len(recs) <= botLogTrimTo {
		return
	}
	recs = recs[len(recs)-botLogTrimTo:]
	var buf strings.Builder
	for _, r := range recs {
		if l, err := json.Marshal(r); err == nil {
			buf.Write(l)
			buf.WriteByte('\n')
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(buf.String()), 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func countLines(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		n++
	}
	return n
}

func readBotLog(path string) []botLogRecord {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []botLogRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var r botLogRecord
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			out = append(out, r)
		}
	}
	return out
}
