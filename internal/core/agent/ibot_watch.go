// Package agent — iBot 文件变更唤醒（M6）。
//
// 设计文档第 1 层的
//
//	wakeup:
//	  - event: file_changed
//	    filter: "**/*.go"
//
// 在这里落地：BotManager 起一个**轮询**目录快照器，检测到匹配某个 bot
// 订阅规则的变更后，经 BotBus 投递一条 From="file" 的唤醒消息——bot 平时
// 零成本挂起，只在真的有文件动了的时候消耗 token。
//
// 为什么是轮询而不是 fsnotify：
//   - 零新依赖。go.mod 里没有 fsnotify，模块缓存里也没有；为一个"可选、
//     默认关闭"的特性引一个 inotify / FSEvents / ReadDirectoryChangesW 的
//     跨平台封装，等于让所有用户承担供应链与构建成本。
//   - 精度够用。唤醒本来就有 20 秒静默窗口和 2 分钟冷却，事件到达的
//     毫秒级精度对最终行为没有任何影响。
//
// 失控保护（与设计文档"五、风险与约束"一一对应）：
//   - 目录排除：.git / node_modules / .icode（bot 自己的 worktree、定义、
//     记忆都在里面）等不入快照——否则在 worktree 里干活的 coder 每写一个
//     文件就会把自己唤醒，形成自激循环。
//   - 静默窗口：最后一次变更之后安静 botWatchDebounce 才投递，一次
//     `go build` 产生的几百个变更只唤醒一轮。
//   - 每 bot 冷却：同一个 bot 两次文件唤醒至少隔 botFileCooldown。
//   - 日预算：复用既有的 DailyTokenBudget，预算耗尽时 bot 只回一句预算
//     提示，不再调模型。
//   - inboxCap：投递箱满即丢弃，丢弃计数暴露在总线上。
//
// 这是 opt-in 能力：默认阵容（lead/coder/reviewer）不订阅文件唤醒，只有
// frontmatter 里写了 file_watch（或 wakeup: file_changed）的 bot 才会被
// 唤醒。没有 bot 订阅时 StartFileWatch 直接返回，一个 goroutine 都不起。
package agent

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// botWatchInterval 是快照轮询周期。
	botWatchInterval = 5 * time.Second
	// botWatchDebounce 是静默窗口：最后一次变更之后安静这么久才投递。
	// 一次构建/安装会连续产生变更，没有这个窗口 bot 会被唤醒很多轮。
	botWatchDebounce = 20 * time.Second
	// botWatchMaxFiles 是快照跟踪的文件数上限。超出即放弃本轮（保留旧
	// 基线）——超大仓库上做全量 stat 是纯粹的 CPU 浪费，而且用一份不完整
	// 的快照做基线会把"没扫到的文件"误判成删除。
	botWatchMaxFiles = 50_000
	// botWatchMaxPaths 是一次唤醒消息里最多列出的路径数（其余只报总数）。
	botWatchMaxPaths = 20
	// botFileCooldown 是同一个 bot 两次文件唤醒之间的最小间隔。
	botFileCooldown = 2 * time.Minute
)

// botWatchSkipDirs 是不进入快照的目录名。绝大多数是构建产物与依赖缓存
// （改了也不算"项目变了"）；`.icode` 则是 bot 自己的地盘——worktree、
// bot 定义、agent memory 都在里面，不排除就会自激。
var botWatchSkipDirs = map[string]bool{
	".git":         true,
	".hg":          true,
	".svn":         true,
	".icode":       true,
	".idea":        true,
	".vscode":      true,
	".gradle":      true,
	".next":        true,
	".turbo":       true,
	".venv":        true,
	"venv":         true,
	"__pycache__":  true,
	"node_modules": true,
	"dist":         true,
	"build":        true,
	"target":       true,
	"vendor":       true,
	"coverage":     true,
}

// fileStamp 是一个文件在快照里的指纹：修改时间 + 字节数。两者之一变了
// 即视为变更——不比对内容，stat 已经是这个轮询器里最贵的一步。
type fileStamp struct {
	mod  time.Time
	size int64
}

// botFileWatcher 轮询项目树，产出"自上次投递以来变了哪些文件"。
type botFileWatcher struct {
	root     string
	interval time.Duration
	debounce time.Duration
	maxFiles int
	// skipAbs 是额外排除的绝对目录（bot 日志目录落在项目里时）。
	skipAbs map[string]bool

	mu       sync.Mutex
	snapshot map[string]fileStamp
	pending  map[string]struct{}
	lastAt   time.Time
	primed   bool
	overflow bool
}

func newBotFileWatcher(root string, extraSkip ...string) *botFileWatcher {
	w := &botFileWatcher{
		root:     filepath.Clean(root),
		interval: botWatchInterval,
		debounce: botWatchDebounce,
		maxFiles: botWatchMaxFiles,
		skipAbs:  map[string]bool{},
		snapshot: map[string]fileStamp{},
		pending:  map[string]struct{}{},
	}
	for _, p := range extraSkip {
		w.addSkip(p)
	}
	return w
}

// addSkip 追加一个需要排除的绝对目录（空串忽略）。宿主在 StartFileWatch
// 之后才 EnableLog 时可以补调一次。
func (w *botFileWatcher) addSkip(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return
	}
	w.mu.Lock()
	w.skipAbs[filepath.Clean(abs)] = true
	w.mu.Unlock()
}

// scan 重新遍历一次项目树并与上一份快照比对；新建/修改/删除都记入
// pending。首次调用只建基线（primed），绝不把"启动时已有的文件"当成
// 变更投递出去——否则进程一启动就把所有订阅 bot 唤醒一轮。
func (w *botFileWatcher) scan(now time.Time) {
	w.mu.Lock()
	limit := w.maxFiles
	skipAbs := make(map[string]bool, len(w.skipAbs))
	for k := range w.skipAbs {
		skipAbs[k] = true
	}
	w.mu.Unlock()

	next := make(map[string]fileStamp, len(w.snapshot))
	overflow := false
	_ = filepath.WalkDir(w.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// 读不到的目录/文件（权限、刚被删）跳过即可，绝不中断整棵树。
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p == w.root {
				return nil
			}
			if botWatchSkipDirs[d.Name()] || skipAbs[filepath.Clean(p)] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // 符号链接/设备文件不跟踪
		}
		if len(next) >= limit {
			overflow = true
			return filepath.SkipAll
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		rel, rerr := filepath.Rel(w.root, p)
		if rerr != nil {
			return nil
		}
		next[filepath.ToSlash(rel)] = fileStamp{mod: info.ModTime(), size: info.Size()}
		return nil
	})

	w.mu.Lock()
	defer w.mu.Unlock()
	w.overflow = overflow
	if overflow {
		// 本次快照不完整：既不能用来判删除，也不能覆盖旧基线。保留现状
		// 等下一轮，pending 里的变更也原样留着。
		return
	}
	if !w.primed {
		w.snapshot, w.primed = next, true
		return
	}
	changed := false
	for rel, st := range next {
		if old, ok := w.snapshot[rel]; !ok || old != st {
			w.pending[rel] = struct{}{}
			changed = true
		}
	}
	for rel := range w.snapshot {
		if _, ok := next[rel]; !ok {
			w.pending[rel] = struct{}{} // 删除也是变更
			changed = true
		}
	}
	w.snapshot = next
	if changed {
		w.lastAt = now
	}
}

// take 在静默窗口结束后取走并清空累积的变更（按路径排序，输出稳定便于
// 断言）。没到静默窗口就返回 nil——变更还在累积。
func (w *botFileWatcher) take(now time.Time) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) == 0 || now.Sub(w.lastAt) < w.debounce {
		return nil
	}
	out := make([]string, 0, len(w.pending))
	for rel := range w.pending {
		out = append(out, rel)
	}
	sort.Strings(out)
	w.pending = map[string]struct{}{}
	w.lastAt = time.Time{}
	return out
}

// matchGlob 判断用 / 分隔的相对路径 name 是否匹配 pattern。
//
// 与 path.Match 的差别只有一条：** 跨目录层级。frontmatter 的 filter 写
// 的是 `**/*.go` 这类跨层通配，而标准库的 `*` 不跨 `/`，所以这里自己实现
// 一份，不引第三方 glob 库。
//
//   - `**` 独占一段，匹配任意多级目录（含零级）；末尾的 `**` 吃掉剩余全部；
//   - `*` / `?` / `[...]` 只在单段内生效（交给 path.Match）。
//
// 大小写敏感：与 path.Match 一致，跨平台行为可预期。
func matchGlob(pattern, name string) bool {
	pattern = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(pattern)), "./")
	name = filepath.ToSlash(name)
	if pattern == "" {
		return false
	}
	return matchGlobSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchGlobSegments(p, n []string) bool {
	for len(p) > 0 {
		if p[0] == "**" {
			if len(p) == 1 {
				return true // 末尾的 ** 吃掉剩余全部层级
			}
			for i := 0; i <= len(n); i++ {
				if matchGlobSegments(p[1:], n[i:]) {
					return true
				}
			}
			return false
		}
		if len(n) == 0 {
			return false
		}
		ok, err := path.Match(p[0], n[0])
		if err != nil || !ok {
			return false
		}
		p, n = p[1:], n[1:]
	}
	return len(n) == 0
}

// matchAnyGlob 任一 pattern 命中即 true。
func matchAnyGlob(patterns []string, name string) bool {
	for _, p := range patterns {
		if matchGlob(p, name) {
			return true
		}
	}
	return false
}

// defaultFileWatchPrompt 是文件变更唤醒的默认正文。措辞刻意保守：文件
// 变了不等于"需要你做点什么"，默认阵容之外的大多数订阅 bot 只在真有事
// 时才该动手。
const defaultFileWatchPrompt = "文件变更唤醒：以下文件刚刚被创建、修改或删除。" +
	"请按你的人设判断是否需要处理；不需要处理就简短说明原因，不要为了响应而响应。" +
	"需要同伴介入时用 @名字 派工。"

// formatFileWakePrompt 拼一条文件唤醒消息：自定义或默认提示 + 变更清单。
// 清单超过 botWatchMaxPaths 条时只列前若干条并注明总数——一次全量构建
// 可能变更上万个文件，全列进 prompt 既贵又没信息量。
func formatFileWakePrompt(custom string, paths []string) string {
	var sb strings.Builder
	if p := strings.TrimSpace(custom); p != "" {
		sb.WriteString(p)
	} else {
		sb.WriteString(defaultFileWatchPrompt)
	}
	sb.WriteString(fmt.Sprintf("\n\n本次变更文件（共 %d 个", len(paths)))
	if len(paths) > botWatchMaxPaths {
		sb.WriteString(fmt.Sprintf("，仅列出前 %d 个", botWatchMaxPaths))
	}
	sb.WriteString("）：\n")
	for i, p := range paths {
		if i >= botWatchMaxPaths {
			break
		}
		sb.WriteString("- " + p + "\n")
	}
	return strings.TrimRight(sb.String(), "\n")
}

// wakeByFile 带冷却地投递一次文件唤醒，返回是否真的投递了。
// 已停止的 bot 不参与；冷却窗口内不重复投递。冷却时刻在投递**之前**落
// 账（与 fireSchedule 同一思路）：投递箱满导致丢弃时，不该每个 tick 重
// 试同一批变更——总线的 dropped 计数会暴露这次丢失。
func (b *IBot) wakeByFile(paths []string, now time.Time) bool {
	b.mu.Lock()
	if b.status == "stopped" {
		b.mu.Unlock()
		return false
	}
	if !b.lastFileWake.IsZero() && now.Sub(b.lastFileWake) < botFileCooldown {
		b.mu.Unlock()
		return false
	}
	b.lastFileWake = now
	b.mu.Unlock()
	return b.bus.Send(BotMessage{
		From: "file", To: b.def.Agent.Name, Type: "user",
		Content: formatFileWakePrompt(b.def.FileWatchPrompt, paths),
	}) == nil
}

// StartFileWatch 启动项目文件变更监听（幂等：已启动是 no-op）。root 是
// 项目根。即使此刻没有任何 bot 订阅，root 也会被记住——之后注册的订阅
// bot 由 Register 补起监听器，不至于订阅静默失效。真正起循环的前提是
// 至少有一个 bot 订阅，默认阵容因此零成本（连 goroutine 都不起）。
func (m *BotManager) StartFileWatch(root string) {
	root = strings.TrimSpace(root)
	if root == "" {
		return
	}
	m.mu.Lock()
	m.watchRoot = root
	if m.watchCancel != nil {
		m.mu.Unlock()
		return
	}
	subscribed := false
	for _, b := range m.bots {
		if len(b.def.FileWatch) > 0 {
			subscribed = true
			break
		}
	}
	w := newBotFileWatcher(root, m.logDir)
	m.mu.Unlock()
	if !subscribed {
		return
	}
	m.startWatcher(w)
}

// startWatcher 接管一个已构造好的监听器并起轮询循环（测试注入快周期用）。
func (m *BotManager) startWatcher(w *botFileWatcher) {
	m.mu.Lock()
	if m.watchCancel != nil {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.watcher, m.watchCancel, m.watchDone = w, cancel, done
	m.mu.Unlock()
	go func() {
		defer close(done)
		w.scan(time.Now()) // 基线：启动时已有的文件不算变更
		tick := time.NewTicker(w.interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				w.scan(now)
				if changes := w.take(now); len(changes) > 0 {
					m.dispatchFileChanges(changes, now)
				}
			}
		}
	}()
}

// stopFileWatch 停止监听（有界等待，绝不挂死调用方）。
func (m *BotManager) stopFileWatch() {
	m.mu.Lock()
	cancel, done := m.watchCancel, m.watchDone
	m.watchCancel, m.watchDone, m.watcher = nil, nil, nil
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

// dispatchFileChanges 把一批变更分发给订阅且命中的 bot。每个 bot 只看
// 自己 filter 命中的那部分——coder 订阅 `**/*.go`、巡检员订阅
// `go.mod`，同一批变更各取所需，互不打扰。
func (m *BotManager) dispatchFileChanges(changes []string, now time.Time) {
	m.mu.Lock()
	bots := make([]*IBot, 0, len(m.bots))
	for _, b := range m.bots {
		bots = append(bots, b)
	}
	m.mu.Unlock()
	for _, b := range bots {
		if len(b.def.FileWatch) == 0 {
			continue
		}
		matched := make([]string, 0, len(changes))
		for _, rel := range changes {
			if matchAnyGlob(b.def.FileWatch, rel) {
				matched = append(matched, rel)
			}
		}
		if len(matched) == 0 {
			continue
		}
		b.wakeByFile(matched, now)
	}
}

// normalizeFileWatch 汇总一个 bot 的文件订阅规则：既支持扁平的
// `file_watch: ["**/*.go"]`，也支持设计文档里的 `wakeup:` 列表
// （event: file_changed + filter）。去重、去空、统一成 / 分隔。
func normalizeFileWatch(direct []string, rules []botWakeRule) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "./")
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, p := range direct {
		add(p)
	}
	for _, r := range rules {
		if !strings.EqualFold(strings.TrimSpace(r.Event), "file_changed") {
			continue
		}
		add(r.Filter)
	}
	return out
}
