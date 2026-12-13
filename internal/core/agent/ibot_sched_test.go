package agent

import (
	"strings"
	"testing"
	"time"
)

// TestBotScheduleNextClampsShortIntervals：every 短间隔抬到 1 分钟，
// 正常间隔不动，daily 定点不受 clamp 影响。
func TestBotScheduleNextClampsShortIntervals(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.Local)
	// every:1s → 抬到 1 分钟。
	next, err := botScheduleNext("every:1s", now)
	if err != nil {
		t.Fatalf("every:1s: %v", err)
	}
	if d := next.Sub(now); d < minBotScheduleInterval {
		t.Fatalf("every:1s clamped to %v, want >= %v", d, minBotScheduleInterval)
	}
	// every:30m 原样。
	next, err = botScheduleNext("every:30m", now)
	if err != nil {
		t.Fatalf("every:30m: %v", err)
	}
	if d := next.Sub(now); d != 30*time.Minute {
		t.Fatalf("every:30m = %v, want 30m", d)
	}
	// daily 不 clamp：08:59:30 发起，09:00 整点触发，间隔仅 30s 也不抬。
	morning := time.Date(2026, 12, 3, 8, 59, 30, 0, time.Local)
	next, err = botScheduleNext("daily:09:00", morning)
	if err != nil {
		t.Fatalf("daily:09:00: %v", err)
	}
	if next.Hour() != 9 || next.Minute() != 0 {
		t.Fatalf("daily:09:00 → %v, want 09:00 same day", next)
	}
}

// TestBotScheduleNextInvalid：无效 schedule 报错（注册路径只留零值）。
// 注意 "cron:0 9 * * *" 自 scheduler 引入 cron 表达式后已是合法格式，
// 这里只用真正的垃圾字符串断言报错路径。
func TestBotScheduleNextInvalid(t *testing.T) {
	if _, err := botScheduleNext("garbage", time.Now()); err == nil {
		t.Fatal("garbage schedule must error")
	}
	if _, err := botScheduleNext("every:", time.Now()); err == nil {
		t.Fatal("empty interval must error")
	}
	if _, err := botScheduleNext("cron:99 99 * * *", time.Now()); err == nil {
		t.Fatal("out-of-range cron fields must error")
	}
}

// TestBotScheduleNextCron：cron 表达式解析出正确的下次唤醒时刻
// （工作日 9 点：周末要跳到下周一）。botScheduleNext 不带 Timezone 时
// 用本机时区，测试里统一用 time.Local 构造参照时刻。
func TestBotScheduleNextCron(t *testing.T) {
	// 2026-12-11 是周五；"0 9 * * 1-5" 只在工作日 9 点触发，
	// 周五 10:00 之后最近一次是下周一 09:00（本机时区）。
	fri := time.Date(2026, 12, 11, 10, 0, 0, 0, time.Local)
	next, err := botScheduleNext("cron:0 9 * * 1-5", fri)
	if err != nil {
		t.Fatalf("valid cron schedule must parse: %v", err)
	}
	want := time.Date(2026, 12, 14, 9, 0, 0, 0, time.Local) // 下周一
	if !next.Equal(want) {
		t.Fatalf("cron next = %v, want %v", next, want)
	}
}

// TestScheduleFiresWake：到期的定时唤醒投递 From="schedule" 消息且
// 自定义 SchedulePrompt 生效；触发后 nextSched 重算（不会每 tick 重发）。
func TestScheduleFiresWake(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["watcher"] = func(n int) string { return "done" }
	m := NewBotManager(r)
	defer m.StopAll()
	def := &BotDef{
		Agent:          AgentDef{Name: "watcher"},
		Schedule:       "every:1h",
		SchedulePrompt: "检查依赖更新",
	}
	if err := m.Register(def); err != nil {
		t.Fatalf("Register: %v", err)
	}
	bot := m.bots["watcher"]
	// 快进：把首次唤醒拨到过去。
	bot.mu.Lock()
	bot.nextSched = time.Now().Add(-time.Second)
	bot.mu.Unlock()

	m.setTickInterval(10 * time.Millisecond)
	m.Start()

	waitFor(t, "scheduled wake", func() bool {
		for _, msg := range m.Bus().History() {
			if msg.From == "schedule" && msg.To == "watcher" {
				return true
			}
		}
		return false
	})
	// 消息内容：自定义 prompt、Type=user（进事件循环正常消费）。
	for _, msg := range m.Bus().History() {
		if msg.From == "schedule" {
			if msg.Content != "检查依赖更新" {
				t.Fatalf("wake content = %q, want custom SchedulePrompt", msg.Content)
			}
			if msg.Type != "user" {
				t.Fatalf("wake type = %q, want user", msg.Type)
			}
			break
		}
	}
	// 触发后重算：nextSched 回到未来（every:1h 不受 clamp）。
	bot.mu.Lock()
	next := bot.nextSched
	bot.mu.Unlock()
	if !next.After(time.Now()) {
		t.Fatalf("nextSched not rescheduled: %v", next)
	}
	if d := time.Until(next); d < 30*time.Minute {
		t.Fatalf("nextSched = %v away, want ~1h", d)
	}
}

// TestScheduleDefaultPrompt：空 SchedulePrompt 用默认文案。
func TestScheduleDefaultPrompt(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["watcher"] = func(n int) string { return "done" }
	m := NewBotManager(r)
	defer m.StopAll()
	if err := m.Register(&BotDef{
		Agent:    AgentDef{Name: "watcher"},
		Schedule: "daily:23:00",
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	bot := m.bots["watcher"]
	bot.mu.Lock()
	bot.nextSched = time.Now().Add(-time.Second)
	bot.mu.Unlock()
	m.setTickInterval(10 * time.Millisecond)
	m.Start()
	waitFor(t, "default schedule prompt", func() bool {
		for _, msg := range m.Bus().History() {
			if msg.From == "schedule" {
				return strings.Contains(msg.Content, "定时唤醒")
			}
		}
		return false
	})
}

// TestScheduleInvalidNeverFires：无效 Schedule 注册成功但永不触发。
func TestScheduleInvalidNeverFires(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["bad"] = func(n int) string { return "x" }
	m := NewBotManager(r)
	defer m.StopAll()
	if err := m.Register(&BotDef{
		Agent:    AgentDef{Name: "bad"},
		Schedule: "not-a-schedule",
	}); err != nil {
		t.Fatalf("Register with invalid schedule should succeed: %v", err)
	}
	m.setTickInterval(10 * time.Millisecond)
	m.Start()
	time.Sleep(100 * time.Millisecond)
	for _, msg := range m.Bus().History() {
		if msg.From == "schedule" {
			t.Fatalf("invalid schedule unexpectedly fired: %+v", msg)
		}
	}
}

// TestNoScheduleBotNeverWakes：无 Schedule 的 bot 不被循环打扰。
func TestNoScheduleBotNeverWakes(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["plain"] = func(n int) string { return "x" }
	m := NewBotManager(r)
	defer m.StopAll()
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "plain"}}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	m.setTickInterval(10 * time.Millisecond)
	m.Start()
	time.Sleep(100 * time.Millisecond)
	for _, msg := range m.Bus().History() {
		if msg.From == "schedule" {
			t.Fatalf("unscheduled bot got a wake: %+v", msg)
		}
	}
}

// TestStopAllStopsScheduleLoop：StopAll 后循环退出、不再触发。
func TestStopAllStopsScheduleLoop(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["watcher"] = func(n int) string { return "x" }
	m := NewBotManager(r)
	if err := m.Register(&BotDef{
		Agent:    AgentDef{Name: "watcher"},
		Schedule: "every:1h",
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	bot := m.bots["watcher"]
	bot.mu.Lock()
	bot.nextSched = time.Now().Add(-time.Second)
	bot.mu.Unlock()
	m.setTickInterval(10 * time.Millisecond)
	m.Start()
	m.StopAll()

	m.mu.Lock()
	stopped := m.schedCancel == nil
	m.mu.Unlock()
	if !stopped {
		t.Fatal("StopAll left the schedule loop running")
	}
	// 循环已停：即使 nextSched 仍在过去也不再投递。
	bot.mu.Lock()
	bot.nextSched = time.Now().Add(-time.Second)
	bot.mu.Unlock()
	time.Sleep(60 * time.Millisecond)
	for _, msg := range m.Bus().History() {
		if msg.From == "schedule" {
			t.Fatalf("wake fired after StopAll: %+v", msg)
		}
	}
}

// TestScheduleStatusExposed：BotStatus 暴露 Schedule/NextWake（API/面板用）。
func TestScheduleStatusExposed(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["watcher"] = func(n int) string { return "x" }
	m := NewBotManager(r)
	defer m.StopAll()
	if err := m.Register(&BotDef{
		Agent:    AgentDef{Name: "watcher"},
		Schedule: "every:2h",
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	st := m.bots["watcher"].Status()
	if st.Schedule != "every:2h" {
		t.Fatalf("Status.Schedule = %q", st.Schedule)
	}
	if st.NextWake.IsZero() {
		t.Fatal("Status.NextWake not populated")
	}
	if d := time.Until(st.NextWake); d < 90*time.Minute {
		t.Fatalf("NextWake = %v away, want ~2h", d)
	}
}
