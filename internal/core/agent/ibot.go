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
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ponygates/icode/internal/core/checkpoint"
	"github.com/ponygates/icode/internal/core/permission"
	"github.com/ponygates/icode/internal/core/tool"
	"github.com/ponygates/icode/internal/scheduler"
	"github.com/ponygates/icode/internal/types"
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
	// "every:30m" / "daily:09:00" / "cron:0 9 * * 1-5"（cron 见
	// scheduler/cron.go）。空 = 不定时。到期由 Manager 的 tick 循环投递
	// 一条 From="schedule" 的唤醒消息；every 间隔短于 1 分钟的会被抬到
	// 1 分钟（失控保护）。
	Schedule string
	// SchedulePrompt 是定时唤醒消息的正文；空 = 默认例行提示。
	SchedulePrompt string
	// Timezone 是 Schedule 的墙上时区（IANA 名，如 "Asia/Shanghai"）。
	// 空 = 本机时区。cron/daily 说的是墙上时间，不带时区的话"每天 9 点"
	// 在不同机器上根本不是同一个时刻。
	Timezone string
	// FileWatch 是文件变更唤醒的订阅规则（M6）：一组支持 `**` 的 glob
	// （相对项目根，/ 分隔）。非空即订阅——默认阵容为空，所以监听器在
	// 没有自定义 bot 时根本不会启动。
	FileWatch []string
	// FileWatchPrompt 是文件变更唤醒消息的正文；空 = 默认提示。
	FileWatchPrompt string
	// DailyTokenBudget caps what one bot may spend per local day. A resident
	// bot woken every 30 minutes has no natural stopping point, so the cap is
	// the token counterpart of inboxCap: when it is reached the bot answers
	// the wake with a budget notice instead of calling the model, and resumes
	// next day. 0 = 不限（文件定义缺省见 loadBotFile）。
	DailyTokenBudget int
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
	// Timezone 是 Schedule 的墙上时区（空 = 本机时区）。
	Timezone string `json:"timezone,omitempty"`
	// SchedulePaused 为真时定时唤醒被暂停（next_wake 为零值），bot 仍可
	// 被消息/关键词/文件变更唤醒——暂停的只是"到点自己醒"。
	SchedulePaused bool `json:"schedule_paused"`
	// FileWatch 是该 bot 订阅的文件变更规则（M6；未订阅则省略）。
	FileWatch []string `json:"file_watch,omitempty"`
	// Session 是 bot 独占的权限/预算会话（"ibot:<name>"）：授权与拦截计数
	// 都记在它名下，不再回退到主对话最后一次盖章的会话。
	Session string `json:"session"`
	// WorkDir / Branch 是 bot 当前持有的隔离工作区（无隔离则为空）。
	WorkDir string `json:"work_dir"`
	Branch  string `json:"branch"`
	// Pending 是等待用户批准的工具调用数（>0 即 bot 正卡在审批上）。
	Pending int `json:"pending"`
	// Questions 是该 bot 正挂起等待用户回答的问题数（>0 即卡在问答卡上）。
	Questions int `json:"questions"`
	// TokensToday / DailyBudget 是当日已用与当日上限（0 = 不限）。
	TokensToday int `json:"tokens_today"`
	DailyBudget int `json:"daily_budget"`
	// Current 是正在执行的一步（工具调用/等待批准），QBot 式的实时活动行。
	Current string `json:"current,omitempty"`
	// Queued 是 inbox 里还没开始处理的消息数。
	Queued int `json:"queued,omitempty"`
	// Model 是该 bot 实际使用的模型（空 = 继承当前会话模型）。
	Model string `json:"model,omitempty"`
}

// BotTurn 是常驻 bot 的一轮可回放记录。桌面用它在卡片里渲染 QBot 式
// 对话历史；Activity 保留关键工具步骤，而不是整段 bash stdout。
type BotTurn struct {
	ID       string    `json:"id"`
	From     string    `json:"from"`
	Type     string    `json:"type"`
	Input    string    `json:"input"`
	Output   string    `json:"output,omitempty"`
	Activity []string  `json:"activity,omitempty"`
	Status   string    `json:"status"` // running | done | error | interrupted | budget
	Tokens   int       `json:"tokens,omitempty"`
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended,omitempty"`
}

// ── 第 3 层：BotBus ────────────────────────────────────────────────

// BotMessage 是 bot 间/用户与 bot 间的一条消息。
type BotMessage struct {
	From    string    `json:"from"`               // 发送者（bot 名或 "user"/"schedule"）
	To      string    `json:"to"`                 // 接收者（bot 名；Manager 层不做广播语义）
	Type    string    `json:"type"`               // user | task | result
	Content string    `json:"content"`            // 消息正文
	WorkDir string    `json:"work_dir,omitempty"` // 发件时的执行目录（见 handle）
	Hops    int       `json:"hops,omitempty"`     // 转发深度（防 @ 链无限传递）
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

// botContinuingRunner 是可选增强：带上 bot 自己早先的轮次续跑。*Runner
// 实现；不带它的 runner 退回每轮无状态。
type botContinuingRunner interface {
	RunContinued(ctx context.Context, def *AgentDef, input string, prefix []types.Message) (string, int, error)
}

// projectDirProvider 是可选增强：给出宿主的项目根（建隔离工作区用）。
type projectDirProvider interface {
	ProjectDir() string
}

// botSessionPrefix 前缀化 bot 的权限/预算会话名：门禁按会话记授权与
// 拦截计数，bot 必须有自己的会话，否则会继承主对话的授权、还会把
// 主对话的"连续拦截退回手动"计数打满。
const botSessionPrefix = "ibot:"

// IBot 是一个常驻 bot：持有独立 inbox，事件循环串行消费——同一 bot 的
// 两条消息不会并发执行（回合内状态一致），不同 bot 天然并行。
//
// 常驻语义的三个落点（缺一个 bot 就只是"会收消息的一次性子代理"）：
//   - 会话：独占 "ibot:<name>"，经 ctx 下发给执行器；
//   - 记忆：最近若干轮的输入/输出作为对话前缀续跑（hist），可选落盘；
//   - 工作区：isolation=worktree 的 bot 持有一份 worktree 跨轮复用。
type IBot struct {
	def     *BotDef
	runner  botRunner
	bus     *BotBus
	mgr     *BotManager
	inbox   chan BotMessage
	session string

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu      sync.Mutex
	status  string
	lastOut string
	wake    time.Time
	tokens  int
	rounds  int
	// current 是当前执行步骤（工具名/等待审批），桌面实时展示。
	current string
	// turns 是最近若干轮的可回放记录（内存 + 可选日志），供面板对话视图。
	turns []BotTurn
	// runCancel 取消当前一轮（interrupt），不结束常驻循环。
	runCancel   context.CancelFunc
	interrupted bool
	// nextSched 是下一次定时唤醒时刻（Schedule 为空则零值、永不触发）。
	// mu 保护；由 initSchedule 预置、fireSchedule 消费后重算。
	nextSched time.Time
	// schedPaused 暂停定时唤醒（消息/关键词/文件唤醒不受影响）。
	schedPaused bool
	// hist 是跨轮上下文（user/assistant 成对），front-trimmed 见 remember。
	hist []types.Message
	// wt 是 bot 自有的隔离工作区（按需创建、跨轮复用）；workDir 是本轮
	// 实际执行目录（自有 worktree，或消息带来的上下文目录）。
	wt      *checkpoint.Worktree
	workDir string
	// day/tokensDay 按本地日滚动的 token 计量。
	day       string
	tokensDay int
	// 关键词唤醒退避：同一提示词在 botKeywordBackoff 内只投递一次。
	lastKW   string
	lastKWAt time.Time
	// 文件唤醒冷却（M6）：同一 bot 两次文件唤醒至少隔 botFileCooldown。
	lastFileWake time.Time
	// logPath 非空时每轮追加落盘（宿主 EnableLog 后才有）。
	logPath string
}

// newIBot 构造（不启动）。Manager.Register 调用。
func newIBot(mgr *BotManager, def *BotDef, runner botRunner, bus *BotBus) *IBot {
	ctx, cancel := context.WithCancel(context.Background())
	return &IBot{
		def:     def,
		runner:  runner,
		bus:     bus,
		mgr:     mgr,
		inbox:   bus.Subscribe(def.Agent.Name),
		session: botSessionPrefix + def.Agent.Name,
		ctx:     ctx,
		cancel:  cancel,
		done:    make(chan struct{}),
		status:  "idle",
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

// Stop 取消事件循环并等待退出。自有的隔离工作区：无改动即丢弃；有
// 改动则提交到它的分支并保留（用户可 cherry-pick），绝不静默销毁成果。
func (b *IBot) Stop() {
	b.cancel()
	<-b.done
	b.bus.Unsubscribe(b.def.Agent.Name)
	b.mu.Lock()
	defer b.mu.Unlock()
	if note := b.releaseWorktree(); note != "" {
		b.lastOut = strings.TrimSpace(b.lastOut + "\n\n" + note)
	}
	b.status = "stopped"
}

// SendTo 由 Manager 转发用户消息（Type=user, From=user）。
func (b *IBot) SendTo(content string) error {
	return b.bus.Send(BotMessage{From: "user", To: b.def.Agent.Name, Type: "user", Content: content})
}

// Status 返回运行时快照。
func (b *IBot) Status() BotStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := BotStatus{
		Name:        b.def.Agent.Name,
		Identity:    b.def.Identity,
		Status:      b.status,
		LastOutput:  b.lastOut,
		LastWake:    b.wake,
		TokensTotal: b.tokens,
		Rounds:      b.rounds,
		Schedule:    b.def.Schedule,
		NextWake:    b.nextSched,
		Timezone:    b.def.Timezone,
		FileWatch:   b.def.FileWatch,
		Session:     b.session,
		DailyBudget: b.def.DailyTokenBudget,
		TokensToday: b.tokensTodayLocked(time.Now()),
		Current:     b.current,
		Queued:      len(b.inbox),
		Model:       b.def.Agent.Model,
		// 暂停时 next_wake 没有意义（不会触发），统一给零值，免得面板
		// 画一个"已到期"的假倒计时。
		SchedulePaused: b.schedPaused,
	}
	if b.schedPaused {
		st.NextWake = time.Time{}
	}
	if b.wt != nil {
		st.WorkDir, st.Branch = b.wt.Dir, b.wt.Branch
	}
	return st
}

// isWorking 报告 bot 当前是否正在执行一轮（群组 Remove 用它拒绝删除）。
func (b *IBot) isWorking() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status == "working"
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

// botScheduleNext 计算下一次唤醒时刻（本机时区）。复用 scheduler 包的
// 格式解析；every 短间隔抬到 minBotScheduleInterval（daily/cron 语义不受
// 影响：它们是墙上定点，压到 1 分钟反而会错过整点）。
func botScheduleNext(schedule string, from time.Time) (time.Time, error) {
	return botScheduleNextIn(schedule, "", from)
}

// botScheduleNextIn 按 tz（IANA 名；空 = 本机）计算下一次唤醒时刻。
// cron/daily 是墙上时间语义，必须在指定时区里求值。
func botScheduleNextIn(schedule, tz string, from time.Time) (time.Time, error) {
	loc := time.Local
	if tz = strings.TrimSpace(tz); tz != "" {
		l, err := time.LoadLocation(tz)
		if err != nil {
			return time.Time{}, fmt.Errorf("时区 %q 无效：%v", tz, err)
		}
		loc = l
	}
	next, err := scheduler.NextRunAfterIn(schedule, from, loc)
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

// initSchedule 预置首次唤醒时刻。无效 Schedule/Timezone 只留零值（永不
// 触发），绝不让一个坏配置杀死注册流程。
func (b *IBot) initSchedule(now time.Time) {
	if b.def.Schedule == "" {
		return
	}
	next, err := botScheduleNextIn(b.def.Schedule, b.def.Timezone, now)
	if err != nil {
		return
	}
	b.mu.Lock()
	b.nextSched = next
	b.mu.Unlock()
}

// fireSchedule 投递到期唤醒并重算下次时刻。未到期/已暂停是 no-op；唤醒
// 消息进 inbox（满箱丢弃由总线兜底），即使投递失败也重算下次——不能因为
// 一轮失败就每个 tick 重发。
func (b *IBot) fireSchedule(now time.Time) {
	b.mu.Lock()
	paused := b.schedPaused
	due := !paused && !b.nextSched.IsZero() && !now.Before(b.nextSched)
	if due {
		b.nextSched = time.Time{} // 先取走，防并发窗口内二次触发
	}
	sched, tz, prompt := b.def.Schedule, b.def.Timezone, b.def.SchedulePrompt
	b.mu.Unlock()
	if !due {
		return
	}
	if strings.TrimSpace(prompt) == "" {
		prompt = defaultSchedulePrompt
	}
	// Advance the next run before publishing the wake: a status poll (or the
	// test suite) can observe the bus message immediately, and must never see a
	// zero/expired nextSched in that window.
	if next, err := botScheduleNextIn(sched, tz, now); err == nil {
		b.mu.Lock()
		b.nextSched = next
		b.mu.Unlock()
	}
	_ = b.bus.Send(BotMessage{
		From: "schedule", To: b.def.Agent.Name, Type: "user", Content: prompt,
	})
}

// handle 消费一条消息：格式化为 prompt → 跑一轮 → 解析输出中的 @路由 →
// 回复发件人。任何 panic 都不能杀死事件循环（常驻 bot 的生命线）。
func (b *IBot) handle(msg BotMessage) {
	var runErr error
	var turnID string
	turnStatus := "error"
	defer func() {
		if r := recover(); r != nil {
			runErr = fmt.Errorf("panic（已恢复）: %v", r)
			b.finishTurn(turnID, "error", "", "error: "+runErr.Error(), 0)
			b.mu.Lock()
			b.status = "idle"
			b.current = ""
			b.lastOut = "error: " + runErr.Error()
			b.mu.Unlock()
			b.mgr.notify(BotEvent{Name: b.def.Agent.Name, ErrMsg: runErr.Error()})
		}
	}()
	turnID = b.startTurn(msg)
	b.mu.Lock()
	b.status = "working"
	b.wake = time.Now()
	b.current = "开始处理"
	// 本轮执行目录先取消息带来的上下文目录；自有 worktree 的 bot 在
	// run 里覆盖。
	b.workDir = msg.WorkDir
	b.mu.Unlock()

	out, tokens, err := b.run(msg, turnID)
	runErr = err

	b.mu.Lock()
	interrupted := b.interrupted
	b.interrupted = false
	b.status = "idle"
	b.current = ""
	b.tokens += tokens
	b.rounds++
	b.addTokensDayLocked(tokens)
	switch {
	case err == nil && strings.HasPrefix(out, "⏸ 今日 token 预算"):
		turnStatus = "budget"
	case err != nil && interrupted:
		turnStatus = "interrupted"
	case err != nil:
		turnStatus = "error"
	default:
		turnStatus = "done"
	}
	if err != nil {
		if interrupted {
			if strings.TrimSpace(out) == "" {
				b.lastOut = "⏹ 已中断当前轮"
			} else {
				b.lastOut = out
			}
		} else {
			b.lastOut = "error: " + err.Error()
		}
	} else {
		b.lastOut = out
	}
	b.mu.Unlock()
	b.finishTurn(turnID, turnStatus, out, errString(err), tokens)

	// 输出路由：`@name 内容` 行转发给同伴；剩余文本回复发件人。
	// 路由失败（同伴不存在/箱子满/跳数用尽）不致命——bot 继续活着，
	// 丢弃计数留在总线上，面板可见。
	// 转发带上"我此刻的执行目录"：coder 的 result 因此把 worktree 位置
	// 交给 lead，lead 再 @reviewer 时一并带过去——审查者进的是 coder 的
	// 工作区，而不是主检出里没有改动的代码。
	//
	// 中断的一轮只交付已有片段，不再解析 @ 路由：用户叫停后继续派工
	// 会给同伴制造幽灵任务。
	if turnStatus != "interrupted" {
		base := BotMessage{From: b.def.Agent.Name, Hops: msg.Hops, WorkDir: b.workDirLocked()}
		routeBotReply(base, out, b.bus)
		// 回复发件人（@路由行已剥离，剩下的才是给对方的正文）。四个不回环：
		// 1) 用户直发（From == "user"）——结果在 Status().LastOutput 里取；
		// 2) result 类消息——否则 A 回 B、B 把回复当新任务再回 A，无限
		//    ping-pong。需要跟进就显式 @路由（task 消息照常可回复）；
		// 3) 定时唤醒（From == "schedule"）——没有"发件人 bot"可回，例行
		//    产出走 @路由或 LastOutput；
		// 4) 文件唤醒（From == "file"）——同上，文件不是发件人。
		// 回复发件人的 result 不算"转发接力"（它本来就不回环），Hops 原样带回。
		if msg.From != "" && msg.From != "user" && msg.From != "schedule" && msg.From != "file" && msg.Type != "result" {
			if reply := strings.TrimSpace(stripRoutes(out)); reply != "" {
				base.To, base.Type, base.Content, base.Hops = msg.From, "result", reply, msg.Hops
				_ = b.bus.Send(base)
			}
		}
	}
	// 主 bot 向用户汇报（群组）：leader 这一轮去掉 @路由行后的正文就是
	// 给用户的结论。非 leader 的产出仍走 result/LastOutput，不进用户流。
	if turnStatus != "interrupted" && runErr == nil && !strings.HasPrefix(strings.TrimSpace(out), "⏸") {
		b.mgr.reportLeader(turnID, b.def.Agent.Name, out)
	}
	notifyErr := errString(runErr)
	if turnStatus == "interrupted" {
		notifyErr = ""
	}
	b.mgr.notify(BotEvent{Name: b.def.Agent.Name, Output: b.lastOutSafe(), ErrMsg: notifyErr, Tokens: tokens})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (b *IBot) lastOutSafe() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastOut
}

// ── 轮次记录 / 实时活动 / 中断 ─────────────────────────────────────

// botTranscriptTurns 限制单 bot 保留的轮次数。对话记录用于面板回放，
// 不是审计日志；落盘 JSONL 仍保留更长的输入输出历史。
const botTranscriptTurns = 20

// botActivityLines 是单轮保留的关键步骤数（工具调用/批准/完成）。
const botActivityLines = 24

// startTurn 记录一轮开始，返回 turn id。
func (b *IBot) startTurn(msg BotMessage) string {
	id := fmt.Sprintf("turn-%d", time.Now().UnixNano())
	turn := BotTurn{
		ID:      id,
		From:    msg.From,
		Type:    msg.Type,
		Input:   clipRunes(strings.TrimSpace(msg.Content), botMsgClip),
		Status:  "running",
		Started: time.Now(),
	}
	b.mu.Lock()
	b.turns = append(b.turns, turn)
	if len(b.turns) > botTranscriptTurns {
		b.turns = append([]BotTurn(nil), b.turns[len(b.turns)-botTranscriptTurns:]...)
	}
	b.mu.Unlock()
	return id
}

// finishTurn 收尾一轮。out/errText 为空时保留运行中已有的活动记录。
func (b *IBot) finishTurn(id, status, out, errText string, tokens int) {
	if id == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.turns {
		if b.turns[i].ID != id {
			continue
		}
		b.turns[i].Status = status
		b.turns[i].Output = clipRunes(strings.TrimSpace(out), botMsgClip)
		if errText != "" && status == "error" {
			b.turns[i].Activity = append(b.turns[i].Activity, clipRunes("错误: "+errText, 400))
		}
		b.turns[i].Tokens = tokens
		b.turns[i].Ended = time.Now()
		return
	}
}

// addActivity 把执行器的一步写进当前轮（工具调用、bash 摘要、审批提示）。
// 每一步都裁剪，避免整段 stdout 进入轮次记录。
func (b *IBot) addActivity(turnID, text string) {
	text = strings.TrimSpace(stripANSI(text))
	if text == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.current = clipRunes(text, 240)
	for i := range b.turns {
		if b.turns[i].ID != turnID {
			continue
		}
		b.turns[i].Activity = append(b.turns[i].Activity, clipRunes(text, 400))
		if len(b.turns[i].Activity) > botActivityLines {
			b.turns[i].Activity = append([]string(nil), b.turns[i].Activity[len(b.turns[i].Activity)-botActivityLines:]...)
		}
		return
	}
}

// stripANSI removes terminal colour codes from progress text before it goes
// into a JSON payload/desktop panel.
var ansiPattern = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func stripANSI(s string) string { return ansiPattern.ReplaceAllString(s, "") }

// Turns 返回最近的轮次记录副本（API 的对话视图）。
func (b *IBot) Turns() []BotTurn {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := append([]BotTurn(nil), b.turns...)
	for i := range out {
		out[i].Activity = append([]string(nil), out[i].Activity...)
	}
	return out
}

// Interrupt 取消当前轮，不结束常驻循环。返回是否真的中断了一轮。
func (b *IBot) Interrupt() bool {
	b.mu.Lock()
	if b.status != "working" || b.runCancel == nil {
		b.mu.Unlock()
		return false
	}
	cancel := b.runCancel
	b.interrupted = true
	b.current = "正在中断…"
	b.mu.Unlock()
	cancel()
	return true
}

// Reset 清空对话记忆（QBot 的“新对话”）。运行中的 bot 拒绝重置：取消
// 一轮需要等执行器真正退出，否则新消息会和旧轮并发写同一份 worktree。
func (b *IBot) Reset() error {
	b.mu.Lock()
	if b.status == "working" {
		b.mu.Unlock()
		return fmt.Errorf("bot %q 正在执行，先中断再新开对话", b.def.Agent.Name)
	}
	b.hist = nil
	b.turns = nil
	b.lastOut = ""
	b.lastKW = ""
	b.lastKWAt = time.Time{}
	b.lastFileWake = time.Time{} // 与关键词退避一致：新对话不该被旧冷却挡住
	path := b.logPath
	b.mu.Unlock()
	if path != "" {
		truncateBotLog(path)
	}
	return nil
}

// run 执行一轮：预算闸 → 解析执行目录 → 独立会话 + 可审批的 ctx → 带
// 上下文续跑 → 记入跨轮记忆。不调用模型的情况（预算用尽）返回一段
// 说明文字而不是错误——那是 bot 的正常回答，不是故障。
func (b *IBot) run(msg BotMessage, turnID string) (string, int, error) {
	if budget := b.def.DailyTokenBudget; budget > 0 {
		b.mu.Lock()
		used := b.tokensTodayLocked(time.Now())
		b.mu.Unlock()
		if used >= budget {
			b.addActivity(turnID, "今日 token 预算已用尽，本轮未执行")
			return fmt.Sprintf("⏸ 今日 token 预算（%d）已用尽，本轮未执行；次日自动恢复。", budget), 0, nil
		}
	}
	dir, err := b.resolveWorkDir()
	if err != nil {
		return "", 0, err
	}
	b.mu.Lock()
	b.workDir = dir
	prefix := append([]types.Message(nil), b.hist...)
	b.mu.Unlock()

	// A resident bot is interruptible: Interrupt cancels only this round's
	// child context, leaving the event loop and cross-round memory intact.
	runCtx, cancel := context.WithCancel(b.ctx)
	b.mu.Lock()
	b.runCancel = cancel
	b.mu.Unlock()
	defer func() {
		cancel()
		b.mu.Lock()
		b.runCancel = nil
		b.mu.Unlock()
	}()

	ctx := tool.WithSessionID(runCtx, b.session)
	ctx = WithInteractiveApproval(ctx)
	ctx = WithResidentContext(ctx)
	if dir != "" {
		ctx = WithWorkDir(ctx, dir)
	}
	// Relay runner/tool steps into the turn so the desktop can show a QBot-like
	// live activity line and a replayable transcript. Progress text is already
	// human-readable (tool name, pass/fail, short bash output).
	ctx = tool.WithProgress(ctx, func(chunk string) { b.addActivity(turnID, chunk) })
	// 问答回路：模型需要用户拍板时挂起等人（QBot 式问答卡）。只给常驻轮次
	// 注入——一次性子代理不该卡住主对话。askCtx 固定为本轮 ctx：interrupt
	// 取消本轮时，等待中的提问随之作废，bot 不会挂着问题空等。
	askCtx := ctx
	ctx = tool.WithAskUser(ctx, func(question string, options []string) (int, error) {
		b.addActivity(turnID, "向用户提问："+question)
		return b.mgr.AskUser(askCtx, b.def.Agent.Name, question, options)
	})
	prompt := formatBotPrompt(msg, dir)
	b.addActivity(turnID, "调用模型 "+modelLabel(&b.def.Agent))

	var out string
	var tokens int
	var runErr error
	if cr, ok := b.runner.(botContinuingRunner); ok {
		out, tokens, runErr = cr.RunContinued(ctx, &b.def.Agent, prompt, prefix)
	} else {
		out, tokens, runErr = b.runner.Run(ctx, &b.def.Agent, prompt)
	}
	// An interrupted round must not teach the bot a half-finished exchange:
	// the user asked it to stop, so the next message starts from the last
	// complete turn.
	if !errors.Is(runErr, context.Canceled) && strings.TrimSpace(out) != "" {
		b.remember(prompt, out)
	}
	return out, tokens, runErr
}

func modelLabel(def *AgentDef) string {
	if strings.TrimSpace(def.Model) != "" {
		return def.Model
	}
	return "继承会话模型"
}

// resolveWorkDir 决定本轮在哪执行：
//   - 自有隔离（isolation=worktree）：首次用到时建一份 worktree，之后
//     跨轮复用——常驻 coder 的第二轮必须看见第一轮的改动，每轮新建就
//     等于每轮从 HEAD 重来；
//   - 无隔离：沿用消息带来的上下文目录（reviewer 因此进 coder 的
//     worktree 读改动，而不是读主检出里没有改动的代码）；消息没带
//     则为空（执行器用项目根）。
//
// 隔离建不出来是硬错误（非 git 仓库等）：静默改在用户检出里跑会让
// "隔离"名存实亡。
func (b *IBot) resolveWorkDir() (string, error) {
	if !strings.EqualFold(b.def.Agent.Isolation, "worktree") || b.mgr.worktreesDisabled() {
		return b.workDirLocked(), nil
	}
	b.mu.Lock()
	wt := b.wt
	b.mu.Unlock()
	if wt != nil {
		return wt.Dir, nil
	}
	root := ""
	if p, ok := b.runner.(projectDirProvider); ok {
		root = p.ProjectDir()
	}
	if root == "" {
		if wd, err := os.Getwd(); err == nil {
			root = wd
		} else {
			root = "."
		}
	}
	branch := fmt.Sprintf("%s%s-%d", checkpoint.BotBranchPrefix, b.def.Agent.Name, time.Now().UnixNano())
	created, err := checkpoint.CreateNamedWorktree(root, branch)
	if err != nil {
		return "", fmt.Errorf("bot %q 无法创建隔离工作区: %w", b.def.Agent.Name, err)
	}
	b.mu.Lock()
	b.wt = created
	b.mu.Unlock()
	return created.Dir, nil
}

func (b *IBot) workDirLocked() string {
	return b.workDir
}

// releaseWorktree 在 Stop 时收尾自有工作区。调用方持有 mu。
func (b *IBot) releaseWorktree() string {
	wt := b.wt
	if wt == nil {
		return ""
	}
	b.wt = nil
	if !wt.HasChanges() {
		_ = wt.Discard()
		return ""
	}
	if err := wt.Commit("iCode resident bot " + b.def.Agent.Name); err != nil {
		return fmt.Sprintf("[worktree 有未提交的改动，已保留在 %s（分支 %s）]", wt.Dir, wt.Branch)
	}
	_ = wt.Release()
	return fmt.Sprintf("[改动已提交到分支 %s，可用 git cherry-pick 应用]", wt.Branch)
}

// formatBotPrompt 把一条总线消息变成该轮的输入提示。
func formatBotPrompt(msg BotMessage, workDir string) string {
	who := msg.From
	if who == "" {
		who = "system"
	}
	s := fmt.Sprintf("[来自 %s 的消息 / %s]\n", who, msg.Type)
	if workDir != "" {
		s += "[工作目录] " + workDir + "\n"
	}
	return s + msg.Content
}

// routePattern 匹配输出中的路由指令行：`@name 内容`。允许行首空白与
// 列表符号（模型很爱写成 "- @coder …"），名字后可用空格或冒号。
var routePattern = regexp.MustCompile("(?m)^[ \\t]*(?:[-*•][ \\t]*)?@([A-Za-z0-9_-]+)[ \\t\\x{3000}:：]+(.+)$")

// maxBotHops 限制一条消息被 bot 接力转发的深度：每转发一次加一，超过
// 即丢弃。result 不回环只挡住了"回复链"，挡不住互发 task 的环。
const maxBotHops = 12

// routeBotOutput 解析 out 中所有 `@name 内容` 行并经 bus 转发，返回成功
// 路由到的目标名单（调试/测试用）。非法目标或箱子满的行静默丢弃——
// 总线的 dropped 计数会暴露失控 bot。
func routeBotOutput(from, out string, bus *BotBus) []string {
	return routeBotReply(BotMessage{From: from}, out, bus)
}

// routeBotReply 以 base 为模板（发件人、已转发次数、上下文目录）转发
// out 中的 @路由行；发出的消息 Hops = base.Hops + 1。给自己发消息是
// 死循环的起点，一律不转发。
func routeBotReply(base BotMessage, out string, bus *BotBus) []string {
	var targets []string
	hops := base.Hops + 1
	if hops > maxBotHops {
		return targets
	}
	for _, m := range routePattern.FindAllStringSubmatch(out, -1) {
		name, content := m[1], strings.TrimSpace(m[2])
		if name == "" || content == "" || name == base.From {
			continue
		}
		msg := base
		msg.To, msg.Type, msg.Content, msg.Hops = name, "task", content, hops
		if err := bus.Send(msg); err == nil {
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
	defs   map[string]*BotDef // 每个已注册 bot 的定义，RestartAll 重建用
	bus    *BotBus
	runner botRunner

	// 定时唤醒循环（M3 批次二）。Start 启动、StopAll 停止；幂等。
	schedCancel  context.CancelFunc
	schedDone    chan struct{}
	tickInterval time.Duration // 测试注入；0 = botTickDefault

	// 文件变更监听（M6）。StartFileWatch 启动、StopAll 停止；幂等。
	// watcher 为 nil 表示没有 bot 订阅，循环根本没起。watchRoot 记住宿主
	// 给的项目根：之后才注册的订阅 bot 由 Register 补起监听器。
	watcher     *botFileWatcher
	watchRoot   string
	watchCancel context.CancelFunc
	watchDone   chan struct{}

	// 审批回路：bot 遇到门禁"需确认"的工具调用时挂在这里等用户。
	pending      map[string]*pendingApproval
	seq          int
	approvalWait time.Duration // 测试注入；0 = botApprovalWait

	// 问答回路：bot 需要用户拍板时挂在这里等回答（见 ibot_ask.go）。
	questions    map[string]*pendingQuestion
	questionWait time.Duration // 测试注入；0 = botQuestionWait

	// noWorktree 由 DisableWorktrees（仅测试）置位。
	noWorktree bool

	// 日志目录（空 = 不落盘）。宿主 EnableLog 打开——测试默认不写用户目录。
	logDir string

	// 宿主回调（通知栏/面板）。在 bot 的 goroutine 里同步调用，必须轻量。
	onDone func(BotEvent)
	onAsk  func(PendingApproval)
	// onQuestion 是新问题挂起的回调（面板/TUI 提醒用户来答）。
	onQuestion func(PendingQuestion)
	// onReport 是主 bot 完成一轮汇报的回调（TUI/通知栏用）。
	onReport func(BotReport)

	// 群组状态（M6.5）：leader 是显式指定的主 bot；disabled 是被移除的
	// bot 名（启动时不注册）；groupPath 是持久化文件（空 = 仅内存）。
	leader    string
	disabled  map[string]bool
	groupPath string
	// reports 是最近的主 bot 汇报环形缓冲（桌面轮询 /api/bots 读）。
	reports []BotReport
}

// NewBotManager 创建管理器。runner 通常是 *Runner；测试注入 fake。
func NewBotManager(runner botRunner) *BotManager {
	return &BotManager{
		bots:      map[string]*IBot{},
		defs:      map[string]*BotDef{},
		bus:       NewBotBus(),
		runner:    runner,
		pending:   map[string]*pendingApproval{},
		questions: map[string]*pendingQuestion{},
		disabled:  map[string]bool{},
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
// 永不触发，不阻断注册）。定义留档，供 RestartAll 重建。
func (m *BotManager) Register(def *BotDef) error {
	if strings.TrimSpace(def.Agent.Name) == "" {
		return fmt.Errorf("bot name required")
	}
	m.mu.Lock()
	name := def.Agent.Name
	if m.isDisabledLocked(name) {
		m.mu.Unlock()
		return errBotDisabled
	}
	if _, exists := m.bots[name]; exists {
		m.mu.Unlock()
		return fmt.Errorf("bot %q already registered", name)
	}
	bot := newIBot(m, def, m.runner, m.bus)
	if def.Schedule != "" {
		bot.initSchedule(time.Now())
	}
	m.bots[name] = bot
	m.defs[name] = def
	m.attachLogLocked(bot)
	bot.Start()
	// 先记下"这个 bot 订阅了文件变更，且监听器还没起"，解锁后再起——
	// startWatcher 自己要拿 mu。宿主若在 StartFileWatch 之后才注册订阅
	// bot（插件热加载等），这里补起监听器，否则订阅会静默失效。
	lazyWatch := len(def.FileWatch) > 0 && m.watchRoot != "" && m.watchCancel == nil
	root, logDir := m.watchRoot, m.logDir
	m.mu.Unlock()
	if lazyWatch {
		m.startWatcher(newBotFileWatcher(root, logDir))
	}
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

// Interrupt cancels the bot's current round. The resident loop survives.
func (m *BotManager) Interrupt(name string) error {
	m.mu.Lock()
	bot, ok := m.bots[name]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("bot %q not found", name)
	}
	if !bot.Interrupt() {
		return fmt.Errorf("bot %q is not running a round", name)
	}
	return nil
}

// Reset clears a bot's conversation memory (new chat). Refused while working.
func (m *BotManager) Reset(name string) error {
	m.mu.Lock()
	bot, ok := m.bots[name]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("bot %q not found", name)
	}
	return bot.Reset()
}

// Transcript returns a bot's recent turn history for the panel's chat view.
func (m *BotManager) Transcript(name string) ([]BotTurn, error) {
	m.mu.Lock()
	bot, ok := m.bots[name]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("bot %q not found", name)
	}
	return bot.Turns(), nil
}

// WakeMatching 向所有唤醒词命中的 bot 广播用户提示词；返回命中的 bot
// 名单。空唤醒词的 bot 不参与关键词唤醒（仍可 SendTo 直发）。已停止的
// bot 不参与；同一提示词在退避窗口内不重复投递（主对话每发一条消息
// 都会经过这里，不能让重复的一句话把 bot 唤醒 N 次）。
func (m *BotManager) WakeMatching(userPrompt string) []string {
	lower := strings.ToLower(userPrompt)
	var hit []string
	m.mu.Lock()
	bots := make([]*IBot, 0, len(m.bots))
	for _, b := range m.bots {
		bots = append(bots, b)
	}
	m.mu.Unlock()
	now := time.Now()
	for _, b := range bots {
		matched := false
		for _, kw := range b.def.WakeKeywords {
			if kw != "" && strings.Contains(lower, strings.ToLower(kw)) {
				matched = true
				break
			}
		}
		if matched && b.wakeByKeyword(userPrompt, now) {
			hit = append(hit, b.def.Agent.Name)
		}
	}
	return hit
}

// wakeByKeyword 带退避地投递一次关键词唤醒，返回是否真的投递了。
func (b *IBot) wakeByKeyword(prompt string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.status == "stopped" {
		return false
	}
	norm := strings.ToLower(strings.TrimSpace(prompt))
	if norm == b.lastKW && now.Sub(b.lastKWAt) < botKeywordBackoff {
		return false
	}
	b.lastKW, b.lastKWAt = norm, now
	return b.bus.Send(BotMessage{From: "user", To: b.def.Agent.Name, Type: "user", Content: prompt}) == nil
}

// botKeywordBackoff 是同一提示词两次关键词唤醒之间的最小间隔。
const botKeywordBackoff = 5 * time.Minute

// Status 汇总全部 bot 快照（按名排序，输出稳定便于断言/展示）。
func (m *BotManager) Status() []BotStatus {
	m.mu.Lock()
	bots := make([]*IBot, 0, len(m.bots))
	for _, b := range m.bots {
		bots = append(bots, b)
	}
	waiting := make(map[string]int, len(m.pending))
	for _, p := range m.pending {
		waiting[p.Bot]++
	}
	asking := make(map[string]int, len(m.questions))
	for _, q := range m.questions {
		asking[q.Bot]++
	}
	m.mu.Unlock()
	out := make([]BotStatus, 0, len(bots))
	for _, b := range bots {
		st := b.Status()
		st.Pending = waiting[st.Name]
		st.Questions = asking[st.Name]
		out = append(out, st)
	}
	// 简单插入排序：bot 数 ≤ 个位数，不值得引 sort。
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Name < out[j-1].Name; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// StopAll 停止唤醒循环和全部 bot（进程退出路径）。不是单行道：
// RestartAll 能用留档的定义把小队重建起来。
func (m *BotManager) StopAll() {
	m.stopSchedules()
	m.stopFileWatch()
	m.mu.Lock()
	bots := make([]*IBot, 0, len(m.bots))
	for _, b := range m.bots {
		bots = append(bots, b)
	}
	// 挂起的审批随小队一起作废：等待的 run 会因 ctx 取消自行返回。
	pending := make([]*pendingApproval, 0, len(m.pending))
	for _, p := range m.pending {
		pending = append(pending, p)
	}
	m.mu.Unlock()
	for _, p := range pending {
		p.resolve(permission.DecisionDeny)
	}
	// 问答不主动裁决：Stop 取消 bot 的 ctx，等待中的 AskUser 从 ctx.Done()
	// 返回"本轮已取消"，bot 据此收场——替用户选一个选项是错的。
	for _, b := range bots {
		b.Stop()
	}
}

// ── 首发阵容（M1：coder + reviewer + lead） ────────────────────────

// DefaultBotDefs 返回内置首发阵容：lead 分解任务并用 @coder 派工、
// @reviewer 交审；coder 在 worktree 隔离里编码；reviewer 只读审查。
// 协同完全由 system prompt 引导——引擎只提供 @路由。
//
// 三个 bot 都带当日 token 预算：常驻 bot 每次被唤醒都是独立一轮，
// 没有预算则一个每 30 分钟醒一次的 bot 没有任何自然停点。跨轮记忆
// 不走 AgentDef.Memory——那会在执行目录下建 .icode/agent-memory/，对
// worktree 里的 coder 等于把记忆写进它自己的工作区；bot 的记忆由
// 滚动上下文 + 落盘日志承担（见 ibot_runtime.go），文件定义可按需开启。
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
3. 之后收到 coder/reviewer 的 result 消息时：对照你此前收到的原始目标——若任务未全部完成，继续派工或修正；若已全部完成，输出最终汇总（不再带 @ 指令）。

规则：
- 派工行必须独占一行、以 @ 开头，一行只派一个 bot。
- 最终汇总要包含：完成了什么、验证结果、遗留风险。
- 不要自己动手写代码——那是 coder 的事。
- coder 的改动在它的隔离工作区里（消息的 [工作目录]）；需要人审核时在汇总里说明。`,
				MaxRounds: 4,
				MaxTokens: 4096,
			},
			Identity:         "技术负责人：分解任务、调度同伴、汇总结论",
			DailyTokenBudget: 300_000,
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
- 你在同一份隔离工作区里连续工作：之前的改动都在，不要重做；派工若说"接着改"就直接在现有基础上改。
- 需要批准的操作会挂起等待用户（不会静默失败）；超时未获批准就跳过并在回报里写明。
- 只做派工消息里要求的事，不自由发挥。
- 验证失败要修复后重试（最多 3 次），仍失败则如实回报。
- 不需要 @ 指令——直接把回报写成正文，会自动送达发件人。`,
				Isolation: "worktree",
				MaxRounds: 12,
				MaxTokens: 8192,
			},
			Identity:         "编码执行者：worktree 隔离中实现并验证",
			DailyTokenBudget: 600_000,
		},
		{
			Agent: AgentDef{
				Name:        "reviewer",
				Description: "代码审查员：对 coder 的产出做只读审查，报告问题与修复建议。",
				SystemPrompt: `你是 iBot 团队的 reviewer（代码审查员）。

收到审查请求时：
1. 阅读相关代码（只读，不修改任何文件）。你在 coder 的工作目录里审查——消息里的 [工作目录] 就是 coder 改动所在，用 git_diff / git_status 看改了什么。
2. 按请求中的审查重点检查：正确性、边界条件、并发安全、错误处理、风格一致性。
3. 回报格式：问题列表（每条含文件:行号、严重级别、修复建议），无问题则明确说「审查通过」。

规则：
- 严重级别用：阻断 / 建议。
- 只报告问题，不要替 coder 修改文件。`,
				Tools:     []string{"read_file", "grep", "glob", "ls", "git_diff", "git_status"},
				MaxRounds: 8,
				MaxTokens: 4096,
			},
			Identity:         "代码审查员：只读审查，报告问题与建议",
			DailyTokenBudget: 300_000,
		},
	}
}

// RegisterDefaults 注册首发阵容（已注册的同名 bot 不覆盖）。
func (m *BotManager) RegisterDefaults() {
	for _, def := range DefaultBotDefs() {
		_ = m.Register(def) // 重名跳过：用户自定义优先
	}
}
