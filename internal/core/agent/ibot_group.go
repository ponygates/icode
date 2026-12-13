// Package agent — iBot 群组（单群模型）。
//
// 一个 iBot 小队 = 一个群。群没有独立的成员表：成员就是当前已注册的
// bot（lead/coder/reviewer + 用户自定义）。群的持久化状态只有两项：
//
//   - leader：谁负责派活、收汇总、向用户汇报（用户可随时改）；
//   - disabled：被手动移除的 bot 名——启动时不再注册，直到重新 add。
//
// 状态存 ~/.icode/ibots/group.json（user 级，与 bot 定义目录同处）。
// LoadGroupState 由宿主在 RegisterFiles/RegisterDefaults **之前**调用；
// 没有调用过时群状态只在内存生效（测试默认不写用户目录）。
//
// 增删语义：Add 只注册并重新启用（不覆盖同名文件）；Remove 只摘除并
// 记入 disabled（不删除文件）。绝不在群操作里动用户的 .md。
//
// 「主 bot → 用户汇报」的落地：leader 完成一轮且去掉 @路由行后仍有实质
// 正文时，投递一条 BotReport 给 SetReportHook（TUI/通知栏用），并保留在
// 一个环形缓冲里供 GET /api/bots 轮询（桌面主对话流用）。
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// errBotDisabled 表示该 bot 在群状态里被手动移除，Register 静默跳过。
// RegisterFiles / RegisterDefaults 都忽略注册错误，因此默认不会因此报错。
var errBotDisabled = errors.New("bot is disabled in group state")

// BotGroupState 是群持久化状态（group.json）。
type BotGroupState struct {
	// Leader 是用户指定的主 bot 名；空 = 自动（优先 lead，否则名字最小者）。
	Leader string `json:"leader,omitempty"`
	// Disabled 是被移除的 bot 名；启动时这些名字不再注册。
	Disabled []string `json:"disabled,omitempty"`
}

// BotReport 是主 bot 完成一轮后向用户投递的汇报。
type BotReport struct {
	ID   string    `json:"id"`
	Bot  string    `json:"bot"`
	Text string    `json:"text"`
	Time time.Time `json:"time"`
}

// botReportRing 保留的最近汇报数（API 轮询与测试读取用）。
const botReportRing = 8

// DefaultGroupStatePath 返回群状态的默认路径（~/.icode/ibots/group.json）。
func DefaultGroupStatePath() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".icode", "ibots", "group.json")
	}
	return ""
}

// LoadGroupState 读取并应用群状态。文件不存在 → 空状态（不报错）。path
// 为空 → 只清空（测试默认，不持久化）。
func (m *BotManager) LoadGroupState(path string) error {
	var st BotGroupState
	if path != "" {
		if data, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(data, &st) // 坏文件按空状态处理，绝不挡启动
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.groupPath = path
	m.leader = strings.TrimSpace(st.Leader)
	m.disabled = map[string]bool{}
	for _, n := range st.Disabled {
		if n != "" {
			m.disabled[n] = true
		}
	}
	return nil
}

// GroupStatePath 返回当前群状态文件路径（未持久化时为 ""）。
func (m *BotManager) GroupStatePath() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.groupPath
}

// saveGroupStateLocked 原子写群状态。groupPath 为空（测试/未接入）时只
// 内存生效，不写盘。调用方持 m.mu。
func (m *BotManager) saveGroupStateLocked() error {
	if m.groupPath == "" {
		return nil
	}
	st := BotGroupState{Leader: m.leader}
	for n := range m.disabled {
		st.Disabled = append(st.Disabled, n)
	}
	sort.Strings(st.Disabled)
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.groupPath), 0o700); err != nil {
		return err
	}
	tmp := m.groupPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.groupPath)
}

// isDisabledLocked reports whether name is in the disabled set. 持 m.mu。
func (m *BotManager) isDisabledLocked(name string) bool {
	return m.disabled != nil && m.disabled[name]
}

// leaderLocked 解析当前主 bot：显式设置的 leader 若在群里则优先；否则
// 回落到 "lead"（若在群里）；再否则取名字最小的已注册 bot。持 m.mu。
func (m *BotManager) leaderLocked() string {
	if m.leader != "" {
		if _, ok := m.bots[m.leader]; ok {
			return m.leader
		}
	}
	if _, ok := m.bots["lead"]; ok {
		return "lead"
	}
	best := ""
	for name := range m.bots {
		if best == "" || name < best {
			best = name
		}
	}
	return best
}

// Leader 返回当前主 bot 名（群为空返回 ""）。
func (m *BotManager) Leader() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.leaderLocked()
}

// TellLeader 把用户消息派给当前主 bot（阻塞投递，非阻塞执行），返回
// 受命的 bot 名。这是"用户只跟主 bot 对话"的入口：主 bot 负责分解、
// 委派 @成员 并收汇总。群为空报错。
func (m *BotManager) TellLeader(content string) (string, error) {
	leader := m.Leader()
	if leader == "" {
		return "", fmt.Errorf("群里还没有 bot：先用 AddBot 加入成员")
	}
	if err := m.SendTo(leader, content); err != nil {
		return leader, err
	}
	return leader, nil
}

// isLeaderName reports whether name is the current leader. 持 m.mu。
func (m *BotManager) isLeaderLocked(name string) bool {
	return name != "" && m.leaderLocked() == name
}

// SetLeader 指定群主 bot。必须在群里且未停止；持久化到群状态。
func (m *BotManager) SetLeader(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.bots[name]; !ok {
		return fmt.Errorf("bot %q 不在群里", name)
	}
	m.leader = name
	return m.saveGroupStateLocked()
}

// AddBot 把一个 bot 加入群：source 可以是裸名字（按 BotDefaultDirs()
// 找 <name>.md，找不到再试内置默认阵容）或 .md 文件路径。会从 disabled
// 里移除（即重新启用）。返回 bot 名。
func (m *BotManager) AddBot(source string) (string, error) {
	def, err := loadBotSource(source)
	if err != nil {
		return "", err
	}
	name := def.Agent.Name
	m.mu.Lock()
	delete(m.disabled, name) // 重新启用
	if _, exists := m.bots[name]; exists {
		m.mu.Unlock()
		return "", fmt.Errorf("bot %q 已在群里", name)
	}
	bot := newIBot(m, def, m.runner, m.bus)
	if def.Schedule != "" {
		bot.initSchedule(time.Now())
	}
	m.bots[name] = bot
	m.defs[name] = def
	m.attachLogLocked(bot)
	bot.Start()
	root, logDir := m.watchRoot, m.logDir
	lazyWatch := len(def.FileWatch) > 0 && root != "" && m.watchCancel == nil
	saveErr := m.saveGroupStateLocked()
	m.mu.Unlock()
	if lazyWatch {
		m.startWatcher(newBotFileWatcher(root, logDir))
	}
	if saveErr != nil {
		return name, fmt.Errorf("bot %q 已加入，但群状态持久化失败: %w", name, saveErr)
	}
	return name, nil
}

// RemoveBot 把一个 bot 从群里摘除并记入 disabled（启动后不再出现）。
// 拒绝：不在群里、是当前主 bot（先 SetLeader）、正在执行（先 Interrupt）。
// 只停循环、释放 worktree、注销 inbox；绝不删除 bot 的 .md 文件。
func (m *BotManager) RemoveBot(name string) error {
	m.mu.Lock()
	bot, ok := m.bots[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("bot %q 不在群里", name)
	}
	if m.isLeaderLocked(name) {
		m.mu.Unlock()
		return fmt.Errorf("%q 是主 bot：请先 SetLeader 指定其他成员为主，再移除", name)
	}
	if bot.isWorking() {
		m.mu.Unlock()
		return fmt.Errorf("%q 正在执行，请先 Interrupt 再移除", name)
	}
	delete(m.bots, name)
	delete(m.defs, name)
	m.disabled[name] = true
	saveErr := m.saveGroupStateLocked()
	m.mu.Unlock()
	bot.Stop() // 停循环、释放 worktree、注销 inbox（不持 m.mu，与 StopAll 一致）
	if saveErr != nil {
		return fmt.Errorf("bot %q 已移除，但群状态持久化失败: %w", name, saveErr)
	}
	return nil
}

// RosterSummary 渲染群里当前成员（含主 bot 标记、身份、状态），注入
// resident 上下文——这样任何成员都能看到"这个群有谁、谁是主、怎么派活"。
// self 是调用方 bot 自己的名字（可为空），命中的行标 "(you)"。
// 没有 bot 时返回 ""。
func (m *BotManager) RosterSummary(self string) string {
	m.mu.Lock()
	names := make([]string, 0, len(m.bots))
	for n := range m.bots {
		names = append(names, n)
	}
	leader := m.leaderLocked()
	bots := make(map[string]*IBot, len(m.bots))
	for n, b := range m.bots {
		bots[n] = b
	}
	m.mu.Unlock()
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	var sb strings.Builder
	sb.WriteString("## SQUAD ROSTER (this group)\n")
	for _, n := range names {
		b := bots[n]
		identity := strings.TrimSpace(b.def.Identity)
		if identity == "" {
			identity = strings.TrimSpace(b.def.Agent.Description)
		}
		status := "idle"
		if st := b.Status().Status; st != "" {
			status = st
		}
		mark := "   "
		if n == leader {
			mark = " ★"
		}
		fmt.Fprintf(&sb, "- %s %s", mark, n)
		if n == self {
			sb.WriteString(" (you)")
		}
		if n == leader {
			sb.WriteString(" (GROUP LEADER：派活、收汇总、向你汇报)")
		}
		if identity != "" {
			sb.WriteString(" — " + identity)
		}
		fmt.Fprintf(&sb, " [%s]\n", status)
	}
	sb.WriteString("委派方式：输出一行 `@成员名 任务` 把任务派给成员；成员完成后会把结果发回给你。\n")
	return sb.String()
}

// LeaderReport 返回最近一次主 bot 汇报（无则 nil）。桌面主对话流轮询
// GET /api/bots 读它，按 ID 去重后追加一条系统消息。
func (m *BotManager) LeaderReport() *BotReport {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.reports) == 0 {
		return nil
	}
	r := m.reports[len(m.reports)-1]
	return &r
}

// SetReportHook 登记主 bot 完成一轮汇报的回调（TUI/通知栏用）。传 nil 清除。
func (m *BotManager) SetReportHook(fn func(BotReport)) {
	m.mu.Lock()
	m.onReport = fn
	m.mu.Unlock()
}

// notifyReport 在 bot goroutine 里投递主 bot 汇报：先进环形缓冲，再同步
// 调回调（回调 panic 不能杀死事件循环）。
func (m *BotManager) notifyReport(r BotReport) {
	m.mu.Lock()
	m.reports = append(m.reports, r)
	if len(m.reports) > botReportRing {
		m.reports = m.reports[len(m.reports)-botReportRing:]
	}
	fn := m.onReport
	m.mu.Unlock()
	if fn == nil {
		return
	}
	defer func() { _ = recover() }()
	fn(r)
}

// reportLeader 若 name 是当前主 bot 且本轮有实质正文，投递一条用户汇报。
// 非 leader 的轮次是 no-op；@路由行已剥离；预算提示、定时例行提示不算
// 汇报。调用方是 bot 的事件循环 goroutine。
func (m *BotManager) reportLeader(turnID, name, out string) {
	m.mu.Lock()
	if !m.isLeaderLocked(name) {
		m.mu.Unlock()
		return
	}
	text := strings.TrimSpace(stripRoutes(out))
	m.mu.Unlock()
	if text == "" || strings.HasPrefix(text, "⏸") || strings.HasPrefix(text, "定时唤醒") {
		return
	}
	m.notifyReport(BotReport{ID: turnID, Bot: name, Text: clipRunes(text, botMsgClip), Time: time.Now()})
}

// loadBotSource 解析 AddBot 的 source：裸名字先在 bot 定义目录里找
// <name>.md，找不到再试内置默认阵容；.md 后缀按文件路径读。
func loadBotSource(source string) (*BotDef, error) {
	src := strings.TrimSpace(source)
	if src == "" {
		return nil, fmt.Errorf("请提供 bot 名或 .md 文件路径")
	}
	if strings.HasSuffix(strings.ToLower(src), ".md") {
		if _, err := os.Stat(src); err != nil {
			return nil, fmt.Errorf("找不到 bot 文件: %s", src)
		}
		return loadBotFile(src)
	}
	for _, dir := range BotDefaultDirs() {
		p := filepath.Join(dir, src+".md")
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return loadBotFile(p)
		}
	}
	if def := findBuiltinBot(src); def != nil {
		return def, nil
	}
	return nil, fmt.Errorf("找不到 bot %q（先在 ~/.icode/ibots/ 或项目 .icode/ibots/ 放 %s.md，或给一个 .md 路径）", src, src)
}

// findBuiltinBot 在内置默认阵容里按名找（移除后重新添加内置 bot 用）。
func findBuiltinBot(name string) *BotDef {
	for _, d := range DefaultBotDefs() {
		if d.Agent.Name == name {
			return d
		}
	}
	return nil
}
