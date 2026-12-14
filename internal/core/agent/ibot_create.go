// Package agent — AI 帮建 bot（/bots create）。
//
// 一句自然语言描述 → 主模型生成 bot 定义文件（frontmatter + 系统提示词
// 正文）→ 写入 bot 目录（默认 ~/.icode/ibots）→ AddBot 入群。对标 X 的
// Custom Groks：用户不需要懂 frontmatter，说清"要一个什么样的伙计"即可。
//
// 安全边界：
//   - 生成器是一个无工具的一次性子代理：AgentDef.Tools 为空意味着全部
//     工具（runner.runScoped 只在 len(Tools)>0 时过滤），所以显式给占位
//     名单换到空工具集——生成只该调一次模型，不该碰文件系统；
//   - 文件只写入 bot 目录；同名文件已存在直接报错，绝不覆盖用户手写的
//     定义文件（删除/覆盖必经同意）；
//   - 生成的 name 经 botNameRe 校验并统一小写（与 loadBotFile 的文件名
//     归一一致），防路径穿越与奇怪字符；
//   - 写入后用 loadBotFile 复核；坏文件当即删除——它是我们刚生成的产物，
//     不是用户数据。
package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ponygates/icode/internal/core/tool"
	"gopkg.in/yaml.v3"
)

// forgeBotNameMaxLen 限制 AI 起的 bot 名长度：@路由、面板、审批列表都要
// 反复显示这个名字，24 字符内可读性才有保证。
const forgeBotNameMaxLen = 24

// forgeSession 是生成器子代理的会话名：与真实 bot 的 "ibot:<name>" 前缀
// 一致但用独立后缀，权限/预算记账不与任何真实 bot 混账。
const forgeSession = botSessionPrefix + "forge"

// forgeSystemPrompt 是生成器的系统提示词：把输出格式钉死到"只给文件内容"，
// 模型多写一句解释都会污染写入磁盘的字节。其中"2~24"与 forgeBotNameMaxLen
// 对应，改上限时同步改这里。
const forgeSystemPrompt = `你是 iCode 的 iBot 定义生成器。用户给你一句自然语言描述，你产出一个 iBot bot 定义文件的完整内容。

输出要求（严格遵守）：
- 只输出文件内容本身：第一行是 ---，然后是 YAML frontmatter，再一行 ---，之后是系统提示词正文。不要任何解释、不要代码围栏。
- frontmatter 必填字段：
  name: bot 的名字，小写字母/数字/连字符，2~24 个字符（群成员用 @名字 给它派活，要短、要一眼看懂）
- 按需选填（没必要的字段不要写）：
  identity: 一句话人设（面板展示）
  description: 职责一句话
  wake_keywords: [触发它的关键词，2~4 个]
  tools: [它需要的工具，只能从这些里选：read_file, write_file, edit_file, bash, grep, glob, todo_write, ask_user_question]
  schedule: every:30m 或 cron:<表达式>（仅当描述明确要定时才写）
  schedule_prompt: 定时醒来干什么（写了 schedule 就必须写）
  daily_token_budget: 500000（定时 bot 建议写，防失控）
  memory: project（需要跨轮记笔记才写）
  isolation: worktree（要改代码才写）
  file_watch: ["**/*.go"] 与 file_watch_prompt:（要被文件变更唤醒才写）
- 正文是它的系统提示词：用"你是……"开头，简体中文，3~8 句，写清职责边界、工作方式、输出要求，不写废话。

工具选择原则：只读分析类用 read_file/grep/glob；写代码的加 write_file/edit_file/bash 并配 isolation: worktree；定时巡检加 schedule 与 daily_token_budget；需要问用户的加 ask_user_question。`

// CreateBot 用主模型把一句自然语言描述变成一个 bot 定义文件并入群。
// dir 为空时写用户级目录（BotDefaultDirs 的第一项，通常是 ~/.icode/ibots）。
// 返回 (bot 名, 文件路径, error)；err 非 nil 时 name 为空、path 尽量给出。
func (m *BotManager) CreateBot(ctx context.Context, desc, dir string) (string, string, error) {
	desc = strings.TrimSpace(desc)
	if desc == "" {
		return "", "", fmt.Errorf("请描述这个 bot 要做什么")
	}
	if len([]rune(desc)) > 2000 {
		return "", "", fmt.Errorf("描述太长（%d 字，上限 2000）——说清职责即可", len([]rune(desc)))
	}
	if dir == "" {
		dirs := BotDefaultDirs()
		if len(dirs) == 0 {
			return "", "", fmt.Errorf("无法定位 bot 目录（HOME 不可用）")
		}
		dir = dirs[0]
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("创建目录 %s 失败: %w", dir, err)
	}

	// 生成器是一次性无工具子代理：主模型一轮直出文件内容。
	gen := &AgentDef{
		Name:         "ibot-forge",
		Description:  "iBot 定义生成器（/bots create）",
		SystemPrompt: forgeSystemPrompt,
		Tools:        []string{"__forge_no_tools__"}, // 空名单=全部工具，占位换空集
		MaxRounds:    1,
		MaxTokens:    4096,
	}
	out, _, err := m.runner.Run(tool.WithSessionID(ctx, forgeSession), gen, "用户描述："+desc)
	if err != nil {
		return "", "", fmt.Errorf("生成失败: %w", err)
	}

	doc := extractForgeDoc(out)
	name, err := forgeBotName(doc)
	if err != nil {
		return "", "", fmt.Errorf("生成的内容没有可用的 name 字段（%v）——换个说法再试，或手写 ~/.icode/ibots/<名字>.md", err)
	}

	path := filepath.Join(dir, name+".md")
	if _, err := os.Stat(path); err == nil {
		return "", path, fmt.Errorf("%s 已存在：不覆盖已有文件；换个名字（换个描述）或先移除该 bot", path)
	}
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		return "", path, fmt.Errorf("写入 %s 失败: %w", path, err)
	}
	// 复核：loadBotFile 与启动加载走同一解析路径，确保下次启动还能认。
	if _, err := loadBotFile(path); err != nil {
		_ = os.Remove(path) // 我们刚生成的坏文件，不是用户数据
		return "", "", fmt.Errorf("生成的内容无法作为 bot 定义加载（%v）——换个说法再试", err)
	}

	botName, err := m.AddBot(path)
	if err != nil {
		// 定义文件已落盘且合法；只是没入群（同名 bot 已在群里等）。
		return "", path, fmt.Errorf("定义已写入 %s，但入群失败: %w", path, err)
	}
	return botName, path, nil
}

// extractForgeDoc 剥掉模型可能自作主张加的代码围栏（```markdown … ```），
// 只留下文件内容本身。没有围栏就原样返回。
func extractForgeDoc(out string) string {
	s := strings.TrimSpace(out)
	if !strings.Contains(s, "```") {
		return s
	}
	// 取第一个围栏到配对闭合围栏之间的内容；首行的语言标记一并剥掉。
	start := strings.Index(s, "```")
	rest := s[start+3:]
	if nl := strings.Index(rest, "\n"); nl >= 0 {
		rest = rest[nl+1:]
	} else {
		rest = strings.TrimPrefix(rest, "markdown")
		rest = strings.TrimPrefix(rest, "yaml")
	}
	if end := strings.Index(rest, "```"); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

// forgeBotName 从生成的文档 frontmatter 里解出 name 并校验（小写、
// botNameRe、长度上限）。文件名与 frontmatter name 用同一个值，与
// loadBotFile 的文件名归一规则保持一致。
func forgeBotName(doc string) (string, error) {
	if !strings.HasPrefix(doc, "---") {
		return "", fmt.Errorf("缺少 frontmatter")
	}
	rest := doc[3:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", fmt.Errorf("frontmatter 未闭合")
	}
	var meta struct {
		Name string `yaml:"name"`
	}
	if err := yaml.Unmarshal([]byte(strings.TrimPrefix(rest[:end], "\n")), &meta); err != nil {
		return "", err
	}
	name := strings.ToLower(strings.TrimSpace(meta.Name))
	if !botNameRe.MatchString(name) {
		return "", fmt.Errorf("name %q 不合法（只能字母/数字/连字符/下划线）", meta.Name)
	}
	if n := len(name); n < 2 || n > forgeBotNameMaxLen {
		return "", fmt.Errorf("name %q 长度 %d 超出 2~%d", meta.Name, n, forgeBotNameMaxLen)
	}
	return name, nil
}
