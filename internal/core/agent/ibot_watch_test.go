package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ── glob ────────────────────────────────────────────────────────────

// TestMatchGlobDoubleStar 覆盖 `**` 跨层语义与单段通配的边界。
func TestMatchGlobDoubleStar(t *testing.T) {
	cases := []struct {
		pattern, name string
		want          bool
	}{
		{"**/*.go", "main.go", true},
		{"**/*.go", "internal/core/agent/ibot.go", true},
		{"**/*.go", "internal/core/agent/ibot.ts", false},
		{"*.go", "main.go", true},
		{"*.go", "internal/main.go", false}, // 单段 * 不跨 /
		{"internal/**/*.go", "internal/core/agent/ibot.go", true},
		{"internal/**/*.go", "internal/ibot.go", true}, // ** 匹配零级
		{"internal/**/*.go", "cmd/ibot.go", false},
		{"src/**", "src/a/b/c.ts", true},
		{"src/**", "src", true},
		{"src/**", "srcx/a.ts", false},
		{"**", "anything/at/all.txt", true},
		{"go.mod", "go.mod", true},
		{"go.mod", "sub/go.mod", false},
		{"a?c.go", "abc.go", true},
		{"a?c.go", "abbc.go", false},
		{"[abc]*.go", "b1.go", true},
		{"[abc]*.go", "d1.go", false},
		{"**/*.go", "Main.GO", false}, // 大小写敏感
		{"", "main.go", false},
	}
	for _, c := range cases {
		if got := matchGlob(c.pattern, c.name); got != c.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", c.pattern, c.name, got, c.want)
		}
	}
}

// TestMatchGlobWindowsSeparators：Windows 上写的反斜杠 pattern 与路径都要
// 归一成 / 再比，否则同一个 `**\*.go` 在两个平台上结果不同。
func TestMatchGlobWindowsSeparators(t *testing.T) {
	if !matchGlob(`**\*.go`, `internal\core\ibot.go`) {
		t.Fatal("backslash pattern/path must normalise to slashes")
	}
	if !matchAnyGlob([]string{"**/*.md", "**/*.go"}, "a/b/c.go") {
		t.Fatal("matchAnyGlob must hit the second pattern")
	}
	if matchAnyGlob([]string{"**/*.md"}, "a/b/c.go") {
		t.Fatal("matchAnyGlob must not hit unrelated pattern")
	}
}

// TestMatchGlobBadPattern：坏 pattern 不能 panic，按不匹配处理。
func TestMatchGlobBadPattern(t *testing.T) {
	if matchGlob("[", "a") {
		t.Fatal("malformed pattern must not match")
	}
}

// ── watcher ─────────────────────────────────────────────────────────

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// TestWatcherBaselineIsNotAChange：首次扫描只建基线——进程一启动就把
// 仓库里现有的几千个文件当成"变更"投递出去，会把所有订阅 bot 唤醒一轮。
func TestWatcherBaselineIsNotAChange(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "main.go"), "package main")
	w := newBotFileWatcher(root)
	now := time.Now()
	w.scan(now)
	if got := w.take(now.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("baseline scan produced changes: %v", got)
	}
}

// TestWatcherDetectsCreateModifyDelete：新建/修改/删除都算变更，路径是
// 相对项目根、/ 分隔、已排序。
func TestWatcherDetectsCreateModifyDelete(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "keep.go"), "package keep")
	writeFile(t, filepath.Join(root, "gone.go"), "package gone")
	w := newBotFileWatcher(root)
	w.debounce = time.Millisecond
	t0 := time.Now()
	w.scan(t0)

	// 新建 + 修改 + 删除，同一轮里发生。
	writeFile(t, filepath.Join(root, "sub", "new.go"), "package sub")
	writeFile(t, filepath.Join(root, "keep.go"), "package keep // edited")
	if err := os.Remove(filepath.Join(root, "gone.go")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	w.scan(t0.Add(time.Second))

	got := w.take(t0.Add(2 * time.Second))
	want := []string{"gone.go", "keep.go", "sub/new.go"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("changes = %v, want %v", got, want)
	}
	// 取走之后清空，不会重复投递同一批。
	if again := w.take(t0.Add(3 * time.Second)); len(again) != 0 {
		t.Fatalf("pending not cleared: %v", again)
	}
}

// TestWatcherSkipsNoisyDirs：构建产物与 .icode（bot 自己的 worktree）不入
// 快照——worktree 里的 coder 每写一个文件就唤醒自己会形成自激循环。
func TestWatcherSkipsNoisyDirs(t *testing.T) {
	root := t.TempDir()
	w := newBotFileWatcher(root)
	w.debounce = time.Millisecond
	t0 := time.Now()
	w.scan(t0)

	for _, dir := range []string{".git", "node_modules", "dist", ".icode/worktrees/coder", "vendor", "__pycache__"} {
		writeFile(t, filepath.Join(root, filepath.FromSlash(dir), "x.go"), "package x")
	}
	writeFile(t, filepath.Join(root, "real.go"), "package real")
	w.scan(t0.Add(time.Second))

	got := w.take(t0.Add(2 * time.Second))
	if strings.Join(got, ",") != "real.go" {
		t.Fatalf("changes = %v, want only real.go", got)
	}
}

// TestWatcherExtraSkipAbs：宿主后来才 EnableLog 到项目内时，补调的
// addSkip 必须真的生效。
func TestWatcherExtraSkipAbs(t *testing.T) {
	root := t.TempDir()
	logs := filepath.Join(root, "logs")
	w := newBotFileWatcher(root)
	w.debounce = time.Millisecond
	w.addSkip(logs)
	t0 := time.Now()
	w.scan(t0)

	writeFile(t, filepath.Join(logs, "coder.jsonl"), "{}")
	writeFile(t, filepath.Join(root, "real.go"), "package real")
	w.scan(t0.Add(time.Second))

	got := w.take(t0.Add(2 * time.Second))
	if strings.Join(got, ",") != "real.go" {
		t.Fatalf("changes = %v, want only real.go", got)
	}
}

// TestWatcherDebounce：变更还在持续时不到静默窗口不投递；安静之后才一次
// 性交付——一次 `go build` 的几百个变更只该唤醒一轮。
func TestWatcherDebounce(t *testing.T) {
	root := t.TempDir()
	w := newBotFileWatcher(root)
	w.debounce = 30 * time.Second
	t0 := time.Now()
	w.scan(t0)

	writeFile(t, filepath.Join(root, "a.go"), "1")
	w.scan(t0.Add(time.Second))
	if got := w.take(t0.Add(2 * time.Second)); len(got) != 0 {
		t.Fatalf("delivered inside debounce window: %v", got)
	}

	// 静默窗口内又来一次变更：lastAt 必须前移，否则 20s 后就会提前投递。
	writeFile(t, filepath.Join(root, "b.go"), "1")
	w.scan(t0.Add(10 * time.Second))
	if got := w.take(t0.Add(31 * time.Second)); len(got) != 0 {
		t.Fatalf("debounce window did not restart on a new change: %v", got)
	}

	got := w.take(t0.Add(50 * time.Second))
	if strings.Join(got, ",") != "a.go,b.go" {
		t.Fatalf("changes = %v, want a.go,b.go", got)
	}
}

// TestWatcherOverflowKeepsBaseline：文件数超限时本轮快照不完整，既不能
// 用来判删除也不能覆盖旧基线。
func TestWatcherOverflowKeepsBaseline(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.go"), "1")
	w := newBotFileWatcher(root)
	w.debounce = time.Millisecond
	w.maxFiles = 1
	t0 := time.Now()
	w.scan(t0)

	writeFile(t, filepath.Join(root, "b.go"), "1")
	writeFile(t, filepath.Join(root, "c.go"), "1")
	w.scan(t0.Add(time.Second))
	if !w.overflow {
		t.Fatal("expected overflow to be recorded")
	}
	if got := w.take(t0.Add(2 * time.Second)); len(got) != 0 {
		t.Fatalf("overflowed scan must not deliver changes: %v", got)
	}
}

// ── prompt ──────────────────────────────────────────────────────────

// TestFormatFileWakePrompt：默认/自定义正文 + 清单截断。
func TestFormatFileWakePrompt(t *testing.T) {
	got := formatFileWakePrompt("", []string{"a.go", "b.go"})
	if !strings.Contains(got, defaultFileWatchPrompt) {
		t.Fatalf("default prompt missing: %q", got)
	}
	if !strings.Contains(got, "- a.go") || !strings.Contains(got, "- b.go") {
		t.Fatalf("paths missing: %q", got)
	}

	got = formatFileWakePrompt("只看分层约束", []string{"a.go"})
	if !strings.HasPrefix(got, "只看分层约束") {
		t.Fatalf("custom prompt must win: %q", got)
	}

	var paths []string
	for i := 0; i < botWatchMaxPaths+5; i++ {
		paths = append(paths, "f"+string(rune('a'+i%26))+".go")
	}
	got = formatFileWakePrompt("", paths)
	if !strings.Contains(got, "仅列出前") {
		t.Fatalf("truncation notice missing: %q", got)
	}
	if n := strings.Count(got, "\n- "); n != botWatchMaxPaths {
		t.Fatalf("listed %d paths, want %d", n, botWatchMaxPaths)
	}
}

// ── registry ────────────────────────────────────────────────────────

// TestNormalizeFileWatch：扁平 file_watch 与设计文档的 wakeup 列表等价，
// 去重、去空、非 file_changed 事件忽略。
func TestNormalizeFileWatch(t *testing.T) {
	got := normalizeFileWatch(
		[]string{" **/*.go ", "./go.mod", "**/*.go", ""},
		[]botWakeRule{
			{Event: "file_changed", Filter: "**/*.md"},
			{Event: "bot_message", Filter: "ignored"},
			{Event: "FILE_CHANGED", Filter: "**/*.ts"},
		},
	)
	want := []string{"**/*.go", "go.mod", "**/*.md", "**/*.ts"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("normalizeFileWatch = %v, want %v", got, want)
	}
	if len(normalizeFileWatch(nil, nil)) != 0 {
		t.Fatal("no rules must mean no subscription")
	}
}

// TestLoadBotFileFileWatch：frontmatter 的 file_watch / wakeup 落到 BotDef。
func TestLoadBotFileFileWatch(t *testing.T) {
	dir := t.TempDir()
	body := `---
identity: 巡检员
file_watch: ["**/*.go"]
file_watch_prompt: 检查分层约束
wakeup:
  - event: file_changed
    filter: "go.mod"
---
你是巡检员。`
	writeFile(t, filepath.Join(dir, "linter.md"), body)
	defs := LoadBotDefs(dir)
	if len(defs) != 1 {
		t.Fatalf("loaded %d defs, want 1", len(defs))
	}
	d := defs[0]
	if strings.Join(d.FileWatch, "|") != "**/*.go|go.mod" {
		t.Fatalf("FileWatch = %v", d.FileWatch)
	}
	if d.FileWatchPrompt != "检查分层约束" {
		t.Fatalf("FileWatchPrompt = %q", d.FileWatchPrompt)
	}
}

// TestLoadBotFileNoFileWatch：没写就是没订阅——默认阵容与普通 bot 不受影响。
func TestLoadBotFileNoFileWatch(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "plain.md"), "---\nidentity: 普通\n---\n你是普通 bot。")
	defs := LoadBotDefs(dir)
	if len(defs) != 1 || len(defs[0].FileWatch) != 0 {
		t.Fatalf("unexpected subscription: %+v", defs)
	}
	for _, d := range DefaultBotDefs() {
		if len(d.FileWatch) != 0 {
			t.Fatalf("built-in bot %q must not subscribe to file changes", d.Agent.Name)
		}
	}
}

// ── dispatch ────────────────────────────────────────────────────────

// TestDispatchFileChangesOnlyMatchingBots：同一批变更，订阅且命中的 bot
// 被唤醒，其余 bot 收不到任何东西。
func TestDispatchFileChangesOnlyMatchingBots(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["goer"] = func(int) string { return "ok" }
	r.replies["md"] = func(int) string { return "ok" }
	r.replies["none"] = func(int) string { return "ok" }
	m := NewBotManager(r)
	defer m.StopAll()
	for _, d := range []*BotDef{
		{Agent: AgentDef{Name: "goer"}, FileWatch: []string{"**/*.go"}},
		{Agent: AgentDef{Name: "md"}, FileWatch: []string{"**/*.md"}},
		{Agent: AgentDef{Name: "none"}},
	} {
		if err := m.Register(d); err != nil {
			t.Fatalf("register %s: %v", d.Agent.Name, err)
		}
	}

	now := time.Now()
	m.dispatchFileChanges([]string{"a.go", "b/c.go"}, now)

	waitFor(t, "goer woken", func() bool { return len(r.seen("goer")) == 1 })
	if len(r.seen("md")) != 0 {
		t.Fatalf("md bot must not be woken: %v", r.seen("md"))
	}
	if len(r.seen("none")) != 0 {
		t.Fatalf("unsubscribed bot must not be woken: %v", r.seen("none"))
	}
	in := r.seen("goer")[0]
	if !strings.Contains(in, "a.go") || !strings.Contains(in, "b/c.go") {
		t.Fatalf("wake message missing changed paths: %q", in)
	}
	if !strings.Contains(in, "[来自 file 的消息") {
		t.Fatalf("wake must be From=file: %q", in)
	}
}

// TestDispatchFileChangesUnmatchedFilter：订阅了但一条都没命中，不唤醒。
func TestDispatchFileChangesUnmatchedFilter(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["goer"] = func(int) string { return "ok" }
	m := NewBotManager(r)
	defer m.StopAll()
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "goer"}, FileWatch: []string{"**/*.go"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	m.dispatchFileChanges([]string{"README.md"}, time.Now())
	time.Sleep(50 * time.Millisecond)
	if len(r.seen("goer")) != 0 {
		t.Fatalf("bot woken by a non-matching change: %v", r.seen("goer"))
	}
}

// TestWakeByFileCooldown：冷却窗口内不重复投递——持续变更不能把一个 bot
// 烧成每轮一次模型调用。
func TestWakeByFileCooldown(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["goer"] = func(int) string { return "ok" }
	m := NewBotManager(r)
	defer m.StopAll()
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "goer"}, FileWatch: []string{"**/*.go"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	bot := m.bots["goer"]

	now := time.Now()
	if !bot.wakeByFile([]string{"a.go"}, now) {
		t.Fatal("first wake must be delivered")
	}
	if bot.wakeByFile([]string{"b.go"}, now.Add(botFileCooldown/2)) {
		t.Fatal("second wake inside cooldown must be suppressed")
	}
	if !bot.wakeByFile([]string{"c.go"}, now.Add(botFileCooldown+time.Second)) {
		t.Fatal("wake after cooldown must be delivered")
	}
}

// TestWakeByFileSkipsStoppedBot：已停止的 bot 不参与文件唤醒。
func TestWakeByFileSkipsStoppedBot(t *testing.T) {
	r := newBotScriptRunner()
	m := NewBotManager(r)
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "goer"}, FileWatch: []string{"**/*.go"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	bot := m.bots["goer"]
	bot.Stop()
	if bot.wakeByFile([]string{"a.go"}, time.Now()) {
		t.Fatal("stopped bot must not be woken")
	}
}

// TestFileWakeDoesNotReplyToSender：文件不是发件人——回复不能经总线回环，
// 否则一个 bot 的输出会被当成新任务再喂回去。
func TestFileWakeDoesNotReplyToSender(t *testing.T) {
	r := newBotScriptRunner()
	r.replies["goer"] = func(int) string { return "看过了，无需处理" }
	m := NewBotManager(r)
	defer m.StopAll()
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "goer"}, FileWatch: []string{"**/*.go"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	m.dispatchFileChanges([]string{"a.go"}, time.Now())
	waitFor(t, "round finished", func() bool { return len(r.seen("goer")) == 1 })
	time.Sleep(50 * time.Millisecond)
	for _, msg := range m.Bus().History() {
		if msg.To == "file" {
			t.Fatalf("file wake must not produce a reply to the sender: %+v", msg)
		}
	}
}

// ── lifecycle ───────────────────────────────────────────────────────

// TestStartFileWatchNoopWithoutSubscribers：没有 bot 订阅时不启动任何
// goroutine——默认阵容必须零成本。
func TestStartFileWatchNoopWithoutSubscribers(t *testing.T) {
	m := NewBotManager(newBotScriptRunner())
	defer m.StopAll()
	m.RegisterDefaults()
	m.StartFileWatch(t.TempDir())
	m.mu.Lock()
	cancel := m.watchCancel
	m.mu.Unlock()
	if cancel != nil {
		t.Fatal("watcher must not start when no bot subscribes")
	}
}

// TestStartFileWatchEmptyRoot：空根目录直接返回，不 panic。
func TestStartFileWatchEmptyRoot(t *testing.T) {
	m := NewBotManager(newBotScriptRunner())
	defer m.StopAll()
	m.StartFileWatch("  ")
	m.mu.Lock()
	cancel := m.watchCancel
	m.mu.Unlock()
	if cancel != nil {
		t.Fatal("watcher must not start without a root")
	}
}

// TestRegisterStartsWatcherLazily：宿主先 StartFileWatch、后注册订阅 bot
// （插件热加载等）时，Register 必须补起监听器——否则订阅会静默失效。
func TestRegisterStartsWatcherLazily(t *testing.T) {
	m := NewBotManager(newBotScriptRunner())
	defer m.StopAll()
	m.StartFileWatch(t.TempDir())
	m.mu.Lock()
	if m.watchCancel != nil {
		m.mu.Unlock()
		t.Fatal("watcher must not start before any bot subscribes")
	}
	m.mu.Unlock()

	if err := m.Register(&BotDef{Agent: AgentDef{Name: "goer"}, FileWatch: []string{"**/*.go"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	m.mu.Lock()
	cancel := m.watchCancel
	done := m.watchDone
	m.mu.Unlock()
	if cancel == nil || done == nil {
		t.Fatal("subscribing bot must bring the watcher up lazily")
	}

	// 再注册一个不订阅的 bot 不能重复起循环。
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "plain"}}); err != nil {
		t.Fatalf("register plain: %v", err)
	}
	m.mu.Lock()
	done2 := m.watchDone
	m.mu.Unlock()
	if done2 != done {
		t.Fatal("watcher must be started exactly once")
	}
}

// TestFileWatchEndToEnd：真实临时目录 + 快周期监听器，写文件 → bot 被
// 唤醒 → 变更路径进了 prompt。
func TestFileWatchEndToEnd(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "existing.go"), "package main")

	r := newBotScriptRunner()
	r.replies["goer"] = func(int) string { return "ok" }
	m := NewBotManager(r)
	defer m.StopAll()
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "goer"}, FileWatch: []string{"**/*.go"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	w := newBotFileWatcher(root)
	w.interval = 10 * time.Millisecond
	w.debounce = 20 * time.Millisecond
	m.startWatcher(w)

	// 基线之后的新文件才是变更。
	writeFile(t, filepath.Join(root, "internal", "core", "new.go"), "package core")
	waitFor(t, "bot woken by the new file", func() bool { return len(r.seen("goer")) == 1 })
	in := r.seen("goer")[0]
	if !strings.Contains(in, "internal/core/new.go") {
		t.Fatalf("wake message missing the new path: %q", in)
	}
	if strings.Contains(in, "existing.go") {
		t.Fatalf("baseline file must not be reported as a change: %q", in)
	}
}

// TestStopAllStopsFileWatch：StopAll 之后监听循环真的退出（进程退出路径
// 不能留下跑着的 goroutine）。
func TestStopAllStopsFileWatch(t *testing.T) {
	m := NewBotManager(newBotScriptRunner())
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "goer"}, FileWatch: []string{"**/*.go"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	w := newBotFileWatcher(t.TempDir())
	w.interval = 10 * time.Millisecond
	m.startWatcher(w)
	m.mu.Lock()
	done := m.watchDone
	m.mu.Unlock()
	if done == nil {
		t.Fatal("watcher not started")
	}
	m.StopAll()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("file watch loop did not exit on StopAll")
	}
}

// TestStatusExposesFileWatch：面板/API 能看到谁订阅了文件唤醒。
func TestStatusExposesFileWatch(t *testing.T) {
	m := NewBotManager(newBotScriptRunner())
	defer m.StopAll()
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "goer"}, FileWatch: []string{"**/*.go"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "plain"}}); err != nil {
		t.Fatalf("register: %v", err)
	}
	for _, st := range m.Status() {
		switch st.Name {
		case "goer":
			if strings.Join(st.FileWatch, "|") != "**/*.go" {
				t.Fatalf("goer FileWatch = %v", st.FileWatch)
			}
		case "plain":
			if len(st.FileWatch) != 0 {
				t.Fatalf("plain bot must report no subscription: %v", st.FileWatch)
			}
		}
	}
}
