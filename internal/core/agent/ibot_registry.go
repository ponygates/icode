// Package agent — iBot 自定义 bot 加载（M3 批次三：bot 市场）。
//
// 用户自定义 bot 与 sub-agent 定义同构：`~/.icode/ibots/*.md`（用户级，
// 全项目可用）+ `<proj>/.icode/ibots/*.md`（项目级，可入库共享）+
// 已安装插件目录（plugins.SubDirs("ibots")，即 bot 市场的分发渠道）。
// 后面的目录覆盖前面的同名 bot；文件定义先于内置阵容注册，因此同名时
// 用户定义胜出（与 sub-agent 的 Load → RegisterDefaults 语义一致）。
//
// 文件格式（frontmatter + 系统提示词正文）：
//
//	---
//	identity: 一句话人设（面板展示；空则取 description）
//	description: 依赖巡检员：扫描依赖更新并汇总风险
//	model: deepseek-v3
//	tools: [read_file, grep, glob, bash]
//	max_rounds: 8
//	max_tokens: 4096
//	memory: project
//	isolation: worktree
//	wake_keywords: [依赖, 更新]
//	schedule: every:30m
//	schedule_prompt: 扫描 go.mod 依赖更新并汇总
//	daily_token_budget: 500000
//	file_watch: ["**/*.go", "go.mod"]
//	file_watch_prompt: 检查刚改动的 Go 代码是否破坏了分层约束
//	wakeup:
//	  - event: file_changed      # 与 file_watch 等价（设计文档第 1 层写法）
//	    filter: "**/*.go"
//	---
//
// 你是依赖巡检员……（系统提示词正文）
//
// file_watch 是 M6 的文件变更唤醒订阅：glob 支持 `**` 跨层通配，路径相对
// 项目根、/ 分隔、大小写敏感。不写即不订阅——内置阵容与未订阅的 bot 完全
// 不受文件变更影响，监听器也不会启动。
//
// daily_token_budget 是该 bot 每天的 token 上限：缺省（0 或不写）按
// defaultFileBotDailyTokens 计，用完当天不再调用模型、次日恢复。一个
// 每 30 分钟醒一次的 bot 必须有停点，所以这里默认收紧而不是默认不限。
//
// memory（user/project/local）是可选的附加项：它会在对应目录下建
// .icode/agent-memory/<bot>/MEMORY.md 让 bot 自己记长期笔记。不写也有
// 记忆——最近若干轮上下文 + ~/.icode/ibot-logs 落盘日志是常驻 bot 的
// 默认记忆机制。
package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ponygates/icode/internal/core/plugins"
	"gopkg.in/yaml.v3"
)

// defaultFileBotDailyTokens 是文件定义 bot 的缺省日预算。
const defaultFileBotDailyTokens = 1_000_000

// botNameRe 匹配合法 bot 名：与 @路由 pattern（routePattern）一致，名字
// 不能被 @路由的 bot 文件没有意义（同伴无法指挥它）。
var botNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// botWakeRule 是 frontmatter 里 `wakeup:` 列表的一项（设计文档第 1 层）。
// 目前只实现 event: file_changed；其余事件（bot_message / user_prompt /
// 定时）由 wake_keywords 与 schedule 字段承担，解析时静默忽略——一个写了
// 未来事件的文件不该因此加载失败。
type botWakeRule struct {
	Event  string `yaml:"event"`
	Filter string `yaml:"filter"`
}

// LoadBotDefs walks directories and loads every *.md file as a BotDef.
// Later directories override earlier ones (name-colliding file wins).
// Unreadable/malformed/ill-named files are skipped — a bad file must never
// block the rest of the squad from starting.
func LoadBotDefs(dirs ...string) []*BotDef {
	byName := map[string]*BotDef{}
	var order []string
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".md") {
				continue
			}
			def, err := loadBotFile(filepath.Join(dir, ent.Name()))
			if err != nil {
				continue
			}
			if _, exists := byName[def.Agent.Name]; !exists {
				order = append(order, def.Agent.Name)
			}
			byName[def.Agent.Name] = def
		}
	}
	out := make([]*BotDef, 0, len(order))
	for _, name := range order {
		out = append(out, byName[name])
	}
	return out
}

// loadBotFile reads a single bot.md file (frontmatter + system prompt body).
func loadBotFile(path string) (*BotDef, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(path)), ".md")
	if !botNameRe.MatchString(name) {
		return nil, fmt.Errorf("bot name %q (from %s) must match %s", name, path, botNameRe.String())
	}

	type botMeta struct {
		Identity        string        `yaml:"identity"`
		Description     string        `yaml:"description"`
		Model           string        `yaml:"model"`
		Tools           []string      `yaml:"tools"`
		MaxRounds       int           `yaml:"max_rounds"`
		MaxTokens       int           `yaml:"max_tokens"`
		Memory          string        `yaml:"memory"`
		Isolation       string        `yaml:"isolation"`
		WakeKeywords    []string      `yaml:"wake_keywords"`
		Schedule        string        `yaml:"schedule"`
		SchedulePrompt  string        `yaml:"schedule_prompt"`
		DailyBudget     *int          `yaml:"daily_token_budget"`
		FileWatch       []string      `yaml:"file_watch"`
		FileWatchPrompt string        `yaml:"file_watch_prompt"`
		Wakeup          []botWakeRule `yaml:"wakeup"`
	}

	body := string(data)
	var meta botMeta
	if strings.HasPrefix(body, "---") {
		rest := body[3:]
		if end := strings.Index(rest, "\n---"); end >= 0 {
			raw := strings.TrimPrefix(rest[:end], "\n")
			_ = yaml.Unmarshal([]byte(raw), &meta)
			body = rest[end+len("\n---"):]
			body = strings.TrimPrefix(body, "\n")
		}
	}

	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("bot %s (from %s) has no system prompt body", name, path)
	}

	def := &BotDef{
		Agent: AgentDef{
			Name:         name,
			Description:  meta.Description,
			Model:        meta.Model,
			SystemPrompt: strings.TrimSpace(body),
			Tools:        meta.Tools,
			MaxRounds:    meta.MaxRounds,
			MaxTokens:    meta.MaxTokens,
			Memory:       NormalizeMemoryScope(meta.Memory).String(),
			Isolation:    strings.TrimSpace(meta.Isolation),
		},
		Identity:         strings.TrimSpace(meta.Identity),
		WakeKeywords:     meta.WakeKeywords,
		Schedule:         strings.TrimSpace(meta.Schedule),
		SchedulePrompt:   meta.SchedulePrompt,
		DailyTokenBudget: defaultFileBotDailyTokens,
		FileWatch:        normalizeFileWatch(meta.FileWatch, meta.Wakeup),
		FileWatchPrompt:  strings.TrimSpace(meta.FileWatchPrompt),
	}
	// 显式写了 daily_token_budget 就以它为准（写 0 = 明确不限）。
	if meta.DailyBudget != nil {
		def.DailyTokenBudget = *meta.DailyBudget
	}
	if def.Agent.MaxRounds <= 0 {
		def.Agent.MaxRounds = 8
	}
	if def.Agent.MaxTokens <= 0 {
		def.Agent.MaxTokens = 4096
	}
	if def.Agent.Description == "" {
		def.Agent.Description = "iBot: " + name
	}
	if def.Identity == "" {
		def.Identity = def.Agent.Description
	}
	return def, nil
}

// RegisterFiles loads bot definitions from dirs and registers them. A name
// clash with an already-registered bot skips the file (first registration
// wins) — callers register file-based bots before RegisterDefaults so user
// definitions override the built-in squad.
func (m *BotManager) RegisterFiles(dirs ...string) {
	for _, def := range LoadBotDefs(dirs...) {
		_ = m.Register(def)
	}
}

// BotDefaultDirs returns the standard paths for user-defined bot files, in
// load order (user home first, then project, then installed plugins — the
// bot market distribution channel).
func BotDefaultDirs() []string {
	var out []string
	if home, err := os.UserHomeDir(); err == nil {
		out = append(out, filepath.Join(home, ".icode", "ibots"))
	}
	if cwd, err := os.Getwd(); err == nil {
		out = append(out, filepath.Join(cwd, ".icode", "ibots"))
	}
	out = append(out, plugins.SubDirs("ibots")...)
	return out
}
