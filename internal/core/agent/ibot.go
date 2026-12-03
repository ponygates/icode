// Package agent — iBot: 常驻事件驱动的多 bot 协同（M1）。
//
// 与一次性 sub-agent（Runner.Run 执行完即销毁）的区别：iBot 是常驻实例，
// 平时零成本挂起，被消息唤醒才消耗 token。bot 之间通过 BotBus 互相发消息，
// 协同模式由 system prompt 引导（lead 分解 → coder 执行 → reviewer 审查），
// 引擎层只提供通用的「输出路由」：bot 每轮输出中形如 `@name 内容` 的行
// 自动经总线转发给对应 bot——任何 bot 都能指挥其他 bot，无需特判。
//
// 五层设计的第 1/2/3 层（定义层 / 实例 / BotBus）；第 4/5 层（API +
// 桌面面板）见 M2，见 docs/iBot设计_2026-12-03.md。
package agent

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ponygates/icode/internal/scheduler"
)

// ── 第 1 层：定义 ──────────────────────────────────────────────────

// BotDef 是常驻 bot 定义：内嵌 AgentDef 作为执行单元（复用 Runner 的
// 模型解析 / 工具循环 / worktree 隔离 / memory），叠加常驻语义字段。
type BotDef struct {
	Agent    AgentDef // 执行单元（Name/Model/SystemPrompt/Tools/... 全部生效）
	Identity string   // 一句话人设，面板/状态展示用
	// WakeKeywords 是用户提示词的唤醒词（小写比较）：Manager 收到用户
	// 广播时只有命中的 bot 才被投递。空 = 不响应关键词唤醒（仍可被
	// 直接发消息唤起）。
	WakeKeywords []string
	// Schedule 定时唤醒计划（M3 批次二）：复用 scheduler 包的格式
	// "every:30m" / "daily:09:00"（不引 cron 库）。空 = 不定时。
	// 到期由 Manager 的 tick 循环投递一条 From="schedule" 的唤醒消息；
	// every 间隔短于 1 分钟的会被抬到 1 分钟（失控保护）。
	Schedule string
	// SchedulePrompt 是定时唤醒消息的正文；空 = 默认例行提示。
	SchedulePrompt string
}

// BotStatus 是一个 bot 的运行时快照（API/面板的数据源）。
type BotStatus struct {
	Name        string    `json:"name"`
	Identity    string    `json:"identity"`
	Status      string    `json:"status"` // idle | working | stopped
	LastOutput  string    `json:"last_output"`
	LastWake    time.Time `json:"last_wake"`
	TokensTotal int       `json:"tokens_total"`
	Rounds      int       `json:"rounds"`
	// M3：定时唤醒状态（空 Schedule 的 bot 为零值）。
	Schedule string    `json:"schedule"`
	NextWake time.Time `json:"next_wake"`
}

// ── 第 3 层：BotBus ────────────────────────────────────────────────

// BotMessage 是 bot 间/用户与 bot 间的一条消息。
type BotMessage struct {
	From    string    `json:"from"`    // 发送者（bot 名或 "user"）
	To      string    `json:"to"`      // 接收者（bot 名；Manager 层不做广播语义）
	Type    string    `json:"type"`    // user | task | result
	Content string    `json:"content"` // 消息正文
	Time    time.Time `json:"time"`
}

// inboxCap 限制单 bot 待处理消息数：bot 是串行消费的，一个失控的协同类
// bot（给同伴疯狂发消息）不能把内存灌爆——满了就丢弃并报错，退避留给 M2。
const inboxCap = 16

// historyCap 限制总线保留的消息条数（环形），供面板/调试回看。
const historyCap = 256

// BotBus 是 bot 间的内存消息总线：按名字路由 + 有界历史。不做持久化、
// 不做分布式——单机单用户场景，进程内 channel 足够（设计文档约束 4）。
type BotBus struct {
	mu      sync.Mutex
	inboxes map[string]chan BotMessage
	history []BotMessage
	dropped int // 因 inbox 满而丢弃的消息数（状态里暴露，方便发现失控 bot）
}

// NewBotBus 创建空总线。
func NewBotBus() *BotBus {
	return &BotBus{inboxes: map[string]chan BotMessage{}}
}

// Subscribe 为 name 注册一个投递箱。重名覆盖旧的（旧 channel 排干即可）。
func (b *BotBus) Subscribe(name string) chan BotMessage {
	ch := make(chan BotMessage, inboxCap)
	b.mu.Lock()
	b.inboxes[name] = ch
	b.mu.Unlock()
	return ch
}

// Unsubscribe 注销投递箱。
func (b *BotBus) Unsubscribe(name string) {
	b.mu.Lock()
	delete(b.inboxes, name)
	b.mu.Unlock()
}

// Send 投递一条消息。接收者必须已 Subscribe，且投递箱未满。
func (b *BotBus) Send(msg BotMessage) error {
	if msg.Time.IsZero() {
		msg.Time = time.Now()
	}
	b.mu.Lock()
	ch, ok := b.inboxes[msg.To]
	if ok {
		select {
		case ch <- msg:
			b.history = append(b.history, msg)
			if len(b.history) > historyCap {
				b.history = b.history[len(b.history)-historyCap:]
			}
			b.mu.Unlock()
			return nil
		default:
			b.dropped++
			b.mu.Unlock()
			return fmt.Errorf("bot %s inbox full (%d), message dropped", msg.To, inboxCap)
		}
	}
	b.mu.Unlock()
	return fmt.Errorf("bot %q not registered", msg.To)
}

// History 返回有界历史的副本。
func (b *BotBus) History() []BotMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]BotMessage(nil), b.history...)
}

// Dropped 返回因投递箱满而丢弃的消息总数。
func (b *BotBus) Dropped() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dropped
}

// ── 第 2 层：iBot 实例（常驻事件循环） ─────────────────────────────

// botRunner 是 IBot 对执行器的最小要求：*Runner 满足，测试注入脚本 fake。
type botRunner interface {
	Run(ctx context.Context, def *AgentDef, input string) (string, int, error)
}

// IBot 是一个常驻 bot：持有独立 inbox，事件循环串行消费——同一 bot 的
// 两条消息不会并发执行（回合内状态一致），不同 bot 天然并行。
type IBot struct {
	def    *BotDef
	runner botRunner
	bus    *BotBus
	inbox  chan BotMessage

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu      sync.Mutex
	status  string
	lastOut string
	wake    time.Time
	tokens  int
	rounds  int
	// nextSched 是下一次定时唤醒时刻（Schedule 为空则零值、永不触发）。
	// mu 保护；由 initSchedule 预置、fireSchedule 消费后重算。
	nextSched time.Time
}

// newIBot 构造（不启动）。Manager.Register 调用。
func newIBot(def *BotDef, runner botRunner, bus *BotBus) *IBot {
	ctx, cancel := context.WithCancel(context.Background())
	return &IBot{
		def:    def,
		runner: runner,
		bus:    bus,
		inbox:  bus.Subscribe(def.Agent.Name),
		ctx:    ctx,
		cancel: cancel,
		done:   make(chan struct{}),
		status: "idle",
	}
}

// Start 启动事件循环 goroutine。被唤醒才跑一轮，平时零成本挂起。
func (b *IBot) Start() {
	go func() {
		defer close(b.done)
		for {
			select {
			case <-b.ctx.Done():
				return
			case msg := <-b.inbox:
				b.handle(msg)
			}
		}
	}()
}

// Stop 取消事件循环并等待退出。
func (b *IBot) Stop() {
	b.cancel()
	<-b.done
	b.bus.Unsubscribe(b.def.Agent.Name)
	b.mu.Lock()
	b.status = "stopped"
	b.mu.Unlock()
}

// SendTo 由 Manager 转发用户消息（Type=user, From=user）。
func (b *IBot) SendTo(content string) error {
	return b.bus.Send(BotMessage{From: "user", To: b.def.Agent.Name, Type: "user", Content: content})
}

// Status 返回运行时快照。
func (b *IBot) Status() BotStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	return BotStatus{
		Name:        b.def.Agent.Name,
		Identity:    b.def.Identity,
		Status:      b.status,
		LastOutput:  b.lastOut,
		LastWake:    b.wake,
		TokensTotal: b.tokens,
		Rounds:      b.rounds,
		Schedule:    b.def.Schedule,
		NextWake:    b.nextSched,
	}
}

// ── 定时唤醒（M3 批次二） ───────────────────────────────────────────

// minBotScheduleInterval 是定时唤醒的最小间隔：every:Ns 中 N < 1 分钟的
// 一律抬到 1 分钟——一个写错间隔的 bot 定义不能每秒烧一轮模型调用。
const minBotScheduleInterval = time.Minute

// botTickDefault 是 Manager 检查到期唤醒的默认周期。
const botTickDefault = 20 * time.Second

// botStopGrace 限定 StopAll 等待 schedule 循环退出的时长（防卡死关不掉）。
const botStopGrace = 3 * time.Second

// defaultSchedulePrompt 是定时唤醒消息的默认正文。
const defaultSchedulePrompt = "定时唤醒：按你设定的周期执行例行任务。完成后如有重要发现，用 @ 指令同步给相关同伴。"

// botScheduleNext 计算下一次唤醒时刻。复用 scheduler 包的格式解析；
// every 短间隔抬到 minBotScheduleInterval（daily 语义不受影响：它不是
// 周期下限而是当日定点，压到 1 分钟反而会错过整点）。
func botScheduleNext(schedule string, from time.Time) (time.Time, error) {
	next, err := scheduler.NextRunAfter(schedule, from)
	if err != nil {
		return time.Time{}, err
	}
	sched := strings.ToLower(strings.TrimSpace(schedule))
	if strings.HasPrefix(sched, "every:") {
		if d := next.Sub(from); d > 0 && d < minBotScheduleInterval {
			next = from.Add(minBotScheduleInterval)
		}
	}
	return next, nil
}

// initSchedule 预置首次唤醒时刻。无效 Schedule 只留零值（永不触发），
// 绝不让一个坏配置杀死注册流程。
func (b *IBot) initSchedule(now time.Time) {
	if b.def.Schedule == "" {
		return
	}
	next, err := botScheduleNext(b.def.Schedule, now)
	if err != nil {
		return
	}
	b.mu.Lock()
	b.nextSched = next
	b.mu.Unlock()
}

// fireSchedule 投递到期唤醒并重算下次时刻。未到期是 no-op；唤醒消息
// 进 inbox（满箱丢弃由总线兜底），即使投递失败也重算下次——不能因为
// 一轮失败就每个 tick 重发。
func (b *IBot) fireSchedule(now time.Time) {
	b.mu.Lock()
	due := !b.nextSched.IsZero() && !now.Before(b.nextSched)
	if due {
		b.nextSched = time.Time{} // 先取走，防并发窗口内二次触发
	}
	b.mu.Unlock()
	if !due {
		return
	}
	prompt := b.def.SchedulePrompt
	if strings.TrimSpace(prompt) == "" {
		prompt = defaultSchedulePrompt
	}
	_ = b.bus.Send(BotMessage{
		From: "schedule", To: b.def.Agent.Name, Type: "user", Content: prompt,
	})
	if next, err := botScheduleNext(b.def.Schedule, now); err == nil {
		b.mu.Lock()
		b.nextSched = next
		b.mu.Unlock()
	}
}

// handle 消费一条消息：格式化为 prompt → 跑一轮 → 解析输出中的 @路由 →
// 回复发件人。任何 panic 都不能杀死事件循环（常驻 bot 的生命线）。
func (b *IBot) handle(msg BotMessage) {
	defer func() {
		if r := recover(); r != nil {
			b.mu.Lock()
			b.status = "idle"
			b.mu.Unlock()
		}
	}()
	b.mu.Lock()
	b.status = "working"
	b.wake = time.Now()
	b.mu.Unlock()

	prompt := formatBotPrompt(msg)
	out, tokens, err := b.runner.Run(b.ctx, &b.def.Agent, prompt)

	b.mu.Lock()
	b.status = "idle"
	b.tokens += tokens
	b.rounds++
	if err != nil {
		b.lastOut = "error: " + err.Error()
	} else {
		b.lastOut = out
	}
	b.mu.Unlock()

	// 输出路由：`@name 内容` 行转发给同伴；剩余文本回复发件人。
	// 路由失败（同伴不存在/箱子满）不致命——bot 继续活着，丢弃计数
	// 留在总线上，M2 面板可见。
	routeBotOutput(b.def.Agent.Name, out, b.bus)
	// 回复发件人（@路由行已剥离，剩下的才是给对方的正文）。三个不回环：
	// 1) 用户直发（From == "user"）——结果在 Status().LastOutput 里取；
	// 2) result 类消息——否则 A 回 B、B 把回复当新任务再回 A，无限
	//    ping-pong。需要跟进就显式 @路由（task 消息照常可回复）；
	// 3) 定时唤醒（From == "schedule"）——没有"发件人 bot"可回，例行
	//    产出走 @路由或 LastOutput。
	if msg.From != "" && msg.From != "user" && msg.From != "schedule" && msg.Type != "result" {
		if reply := strings.TrimSpace(stripRoutes(out)); reply != "" {
			_ = b.bus.Send(BotMessage{
				From: b.def.Agent.Name, To: msg.From, Type: "result",
				Content: reply,
			})
		}
	}
}

// formatBotPrompt 把一条总线消息变成该轮的输入提示。
func formatBotPrompt(msg BotMessage) string {
	who := msg.From
	if who == "" {
		who = "system"
	}
	return fmt.Sprintf("[来自 %s 的消息 / %s]\n%s", who, msg.Type, msg.Content)
}

// routePattern 匹配输出中的路由指令行：`@name 内容`（@ 后跟 bot 名）。
var routePattern = regexp.MustCompile(`(?m)^@([A-Za-z0-9_-]+)[ \t]+(.+)$`)

// routeBotOutput 解析 out 中所有 `@name 内容` 行并经 bus 转发，返回成功
// 路由到的目标名单（调试/测试用）。非法目标或箱子满的行静默丢弃——
// 总线的 dropped 计数会暴露失控 bot。
func routeBotOutput(from, out string, bus *BotBus) []string {
	var targets []string
	for _, m := range routePattern.FindAllStringSubmatch(out, -1) {
		name, content := m[1], strings.TrimSpace(m[2])
		if name == "" || content == "" {
			continue
		}
		if err := bus.Send(BotMessage{From: from, To: name, Type: "task", Content: content}); err == nil {
			targets = append(targets, name)
		}
	}
	return targets
}

// stripRoutes 移除输出中的路由行，剩下的才是「给发件人的回复」。
func stripRoutes(out string) string {
	return routePattern.ReplaceAllString(out, "")
}

// ── Manager：bot 生命周期 + 用户入口 ───────────────────────────────

// BotManager 管理一组常驻 bot：注册/停止、用户直发、关键词唤醒广播、
// 定时唤醒循环（M3）、状态汇总。M2 的 /api/bots 直接包一层 HTTP 调这里。
type BotManager struct {
	mu     sync.Mutex
	bots   map[string]*IBot
	bus    *BotBus
	runner botRunner

	// 定时唤醒循环（M3 批次二）。Start 启动、StopAll 停止；幂等。
	schedCancel  context.CancelFunc
	schedDone    chan struct{}
	tickInterval time.Duration // 测试注入；0 = botTickDefault
}

// NewBotManager 创建管理器。runner 通常是 *Runner；测试注入 fake。
func NewBotManager(runner botRunner) *BotManager {
	return &BotManager{
		bots:   map[string]*IBot{},
		bus:    NewBotBus(),
		runner: runner,
	}
}

// Start 启动定时唤醒检查循环（幂等：已启动是 no-op）。到期的 Schedule
// 消息由循环投递；没有带 Schedule 的 bot 时循环仍空转（单 goroutine，
// 每 20 秒一次 map 扫描，成本可忽略）。
func (m *BotManager) Start() {
	m.mu.Lock()
	if m.schedCancel != nil {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.schedCancel = cancel
	done := make(chan struct{})
	m.schedDone = done
	interval := m.tickInterval
	if interval <= 0 {
		interval = botTickDefault
	}
	m.mu.Unlock()
	go func() {
		defer close(done)
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				m.wakeDueSchedules(now)
			}
		}
	}()
}

// setTickInterval 覆盖唤醒检查周期（测试专用，须在 Start 前调用）。
func (m *BotManager) setTickInterval(d time.Duration) {
	m.mu.Lock()
	m.tickInterval = d
	m.mu.Unlock()
}

// wakeDueSchedules 扫描全部 bot，投递到期的定时唤醒。
func (m *BotManager) wakeDueSchedules(now time.Time) {
	m.mu.Lock()
	bots := make([]*IBot, 0, len(m.bots))
	for _, b := range m.bots {
		bots = append(bots, b)
	}
	m.mu.Unlock()
	for _, b := range bots {
		b.fireSchedule(now)
	}
}

// stopSchedules 停止唤醒循环（有界等待，绝不挂死调用方）。
func (m *BotManager) stopSchedules() {
	m.mu.Lock()
	cancel, done := m.schedCancel, m.schedDone
	m.schedCancel, m.schedDone = nil, nil
	m.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(botStopGrace):
	}
}

// Bus 暴露总线（测试/调试用；M2 API 层读 History）。
func (m *BotManager) Bus() *BotBus { return m.bus }

// Register 注册并启动一个常驻 bot。带 Schedule 的 bot 同时预置首次
// 唤醒时刻（循环已在跑则立即纳入检查；无效 Schedule 只是零值——
// 永不触发，不阻断注册）。
func (m *BotManager) Register(def *BotDef) error {
	if strings.TrimSpace(def.Agent.Name) == "" {
		return fmt.Errorf("bot name required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	name := def.Agent.Name
	if _, exists := m.bots[name]; exists {
		return fmt.Errorf("bot %q already registered", name)
	}
	bot := newIBot(def, m.runner, m.bus)
	if def.Schedule != "" {
		bot.initSchedule(time.Now())
	}
	m.bots[name] = bot
	bot.Start()
	return nil
}

// SendTo 用户向指定 bot 发消息（阻塞投递，非阻塞执行）。
func (m *BotManager) SendTo(name, content string) error {
	m.mu.Lock()
	bot, ok := m.bots[name]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("bot %q not found", name)
	}
	return bot.SendTo(content)
}

// WakeMatching 向所有唤醒词命中的 bot 广播用户提示词；返回命中的 bot
// 名单。空唤醒词的 bot 不参与关键词唤醒（仍可 SendTo 直发）。
func (m *BotManager) WakeMatching(userPrompt string) []string {
	lower := strings.ToLower(userPrompt)
	var hit []string
	m.mu.Lock()
	bots := make([]*IBot, 0, len(m.bots))
	for _, b := range m.bots {
		bots = append(bots, b)
	}
	m.mu.Unlock()
	for _, b := range bots {
		for _, kw := range b.def.WakeKeywords {
			if kw != "" && strings.Contains(lower, strings.ToLower(kw)) {
				if err := b.SendTo(userPrompt); err == nil {
					hit = append(hit, b.def.Agent.Name)
				}
				break
			}
		}
	}
	return hit
}

// Status 汇总全部 bot 快照（按名排序，输出稳定便于断言/展示）。
func (m *BotManager) Status() []BotStatus {
	m.mu.Lock()
	bots := make([]*IBot, 0, len(m.bots))
	for _, b := range m.bots {
		bots = append(bots, b)
	}
	m.mu.Unlock()
	out := make([]BotStatus, 0, len(bots))
	for _, b := range bots {
		out = append(out, b.Status())
	}
	// 简单插入排序：bot 数 ≤ 个位数，不值得引 sort。
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Name < out[j-1].Name; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// StopAll 停止唤醒循环和全部 bot（进程退出路径）。
func (m *BotManager) StopAll() {
	m.stopSchedules()
	m.mu.Lock()
	bots := make([]*IBot, 0, len(m.bots))
	for _, b := range m.bots {
		bots = append(bots, b)
	}
	m.mu.Unlock()
	for _, b := range bots {
		b.Stop()
	}
}

// ── 首发阵容（M1：coder + reviewer + lead） ────────────────────────

// DefaultBotDefs 返回内置首发阵容：lead 分解任务并用 @coder 派工、
// @reviewer 交审；coder 在 worktree 隔离里编码；reviewer 只读审查。
// 协同完全由 system prompt 引导——引擎只提供 @路由。
func DefaultBotDefs() []*BotDef {
	return []*BotDef{
		{
			Agent: AgentDef{
				Name:        "lead",
				Description: "任务分解与汇总：把用户目标拆成子任务派给 coder，完成后交 reviewer 审查，最后给出统一结论。",
				SystemPrompt: `你是 iBot 团队的 lead（技术负责人）。

收到任务时：
1. 把目标拆成 1-3 个具体子任务。
2. 每个子任务写成单独一行派工指令，格式必须是：
@coder <具体的编码子任务，含文件路径与验收标准>
需要审查时再加一行：
@reviewer <审查重点>
3. 之后收到 coder/reviewer 的 result 消息时：若任务未全部完成，继续派工或修正；若已全部完成，输出最终汇总（不再带 @ 指令）。

规则：
- 派工行必须独占一行、以 @ 开头，一行只派一个 bot。
- 最终汇总要包含：完成了什么、验证结果、遗留风险。
- 不要自己动手写代码——那是 coder 的事。`,
				MaxRounds: 4,
				MaxTokens: 4096,
			},
			Identity: "技术负责人：分解任务、调度同伴、汇总结论",
		},
		{
			Agent: AgentDef{
				Name:        "coder",
				Description: "编码执行者：在 worktree 隔离中完成 lead 派发的编码任务并回报。",
				SystemPrompt: `你是 iBot 团队的 coder（编码执行者）。

收到派工消息时：
1. 按任务要求实现/修改代码，保持最小改动。
2. 修改后运行项目的测试或构建命令验证。
3. 回报格式：改了哪些文件、验证命令与结果、任何注意事项。

规则：
- 只做派工消息里要求的事，不自由发挥。
- 验证失败要修复后重试（最多 3 次），仍失败则如实回报。
- 不需要 @ 指令——直接把回报写成正文，会自动送达发件人。`,
				Isolation: "worktree",
				MaxRounds: 12,
				MaxTokens: 8192,
			},
			Identity: "编码执行者：worktree 隔离中实现并验证",
		},
		{
			Agent: AgentDef{
				Name:        "reviewer",
				Description: "代码审查员：对 coder 的产出做只读审查，报告问题与修复建议。",
				SystemPrompt: `你是 iBot 团队的 reviewer（代码审查员）。

收到审查请求时：
1. 阅读相关代码（只读，不修改任何文件）。
2. 按请求中的审查重点检查：正确性、边界条件、并发安全、错误处理、风格一致性。
3. 回报格式：问题列表（每条含文件:行号、严重级别、修复建议），无问题则明确说「审查通过」。

规则：
- 严重级别用：阻断 / 建议。
- 只报告问题，不要替 coder 修改文件。`,
				Tools:     []string{"read_file", "grep", "glob", "ls", "git_diff", "git_status"},
				MaxRounds: 8,
				MaxTokens: 4096,
			},
			Identity: "代码审查员：只读审查，报告问题与建议",
		},
	}
}

// RegisterDefaults 注册首发阵容（已注册的同名 bot 不覆盖）。
func (m *BotManager) RegisterDefaults() {
	for _, def := range DefaultBotDefs() {
		_ = m.Register(def) // 重名跳过：用户自定义优先
	}
}
