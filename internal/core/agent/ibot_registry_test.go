package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeBotFile 在 dir 写一个 bot 定义文件（测试辅助）。
func writeBotFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

const sampleDepBot = `---
identity: 依赖巡检员
description: 扫描依赖更新并汇总风险
model: deepseek-v3
tools: [read_file, grep, glob]
max_rounds: 6
max_tokens: 2048
wake_keywords: [依赖, 升级]
schedule: every:30m
schedule_prompt: 扫描依赖更新
---
你是依赖巡检员。检查 go.mod 并汇报过期依赖。
`

// TestLoadBotDefsFromDir：frontmatter 全字段 + 正文解析。
func TestLoadBotDefsFromDir(t *testing.T) {
	dir := t.TempDir()
	writeBotFile(t, dir, "dep-watcher.md", sampleDepBot)
	defs := LoadBotDefs(dir)
	if len(defs) != 1 {
		t.Fatalf("defs = %d, want 1", len(defs))
	}
	d := defs[0]
	if d.Agent.Name != "dep-watcher" {
		t.Fatalf("name = %q", d.Agent.Name)
	}
	if d.Identity != "依赖巡检员" {
		t.Fatalf("identity = %q", d.Identity)
	}
	if d.Agent.Model != "deepseek-v3" || d.Agent.MaxRounds != 6 || d.Agent.MaxTokens != 2048 {
		t.Fatalf("agent def mismatch: %+v", d.Agent)
	}
	if len(d.Agent.Tools) != 3 || d.Agent.Tools[0] != "read_file" {
		t.Fatalf("tools = %v", d.Agent.Tools)
	}
	if len(d.WakeKeywords) != 2 || d.WakeKeywords[0] != "依赖" {
		t.Fatalf("wake_keywords = %v", d.WakeKeywords)
	}
	if d.Schedule != "every:30m" || d.SchedulePrompt != "扫描依赖更新" {
		t.Fatalf("schedule fields: %q / %q", d.Schedule, d.SchedulePrompt)
	}
	if !strings.Contains(d.Agent.SystemPrompt, "依赖巡检员") {
		t.Fatalf("system prompt = %q", d.Agent.SystemPrompt)
	}
}

// TestLoadBotDefsDefaults：缺省字段填默认值（identity ← description ←
// "iBot: name"；max_rounds/max_tokens 兜底）。
func TestLoadBotDefsDefaults(t *testing.T) {
	dir := t.TempDir()
	writeBotFile(t, dir, "minimal.md", "---\n---\n干活。\n")
	defs := LoadBotDefs(dir)
	if len(defs) != 1 {
		t.Fatalf("defs = %d, want 1", len(defs))
	}
	d := defs[0]
	if d.Agent.MaxRounds != 8 || d.Agent.MaxTokens != 4096 {
		t.Fatalf("defaults not applied: %+v", d.Agent)
	}
	if d.Agent.Description != "iBot: minimal" {
		t.Fatalf("description = %q", d.Agent.Description)
	}
	if d.Identity != "iBot: minimal" {
		t.Fatalf("identity = %q", d.Identity)
	}
}

// TestLoadBotDefsLaterDirOverrides：后目录同名覆盖先目录。
func TestLoadBotDefsLaterDirOverrides(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	writeBotFile(t, a, "watcher.md", "---\nidentity: 旧版\n---\n旧提示。\n")
	writeBotFile(t, b, "watcher.md", "---\nidentity: 新版\n---\n新提示。\n")
	defs := LoadBotDefs(a, b)
	if len(defs) != 1 {
		t.Fatalf("defs = %d, want 1", len(defs))
	}
	if defs[0].Identity != "新版" || !strings.Contains(defs[0].Agent.SystemPrompt, "新提示") {
		t.Fatalf("later dir did not override: %+v", defs[0])
	}
}

// TestLoadBotDefsSkipsBadFiles：非法名字（@路由匹配不了）、空正文、非
// .md 的文件全部跳过，不影响其余文件。
func TestLoadBotDefsSkipsBadFiles(t *testing.T) {
	dir := t.TempDir()
	writeBotFile(t, dir, "bad name.md", "---\n---\n正文。\n")             // 空格名：@路由无法寻址
	writeBotFile(t, dir, "empty-body.md", "---\nidentity: x\n---\n\n") // 空正文
	writeBotFile(t, dir, "notes.txt", "not a bot")                     // 非 .md
	writeBotFile(t, dir, "good.md", "---\n---\n干活。\n")
	defs := LoadBotDefs(dir)
	if len(defs) != 1 || defs[0].Agent.Name != "good" {
		t.Fatalf("defs = %+v, want only [good]", defs)
	}
}

// TestRegisterFilesRegistersCustomBot：文件 bot 注册进 Manager 并按
// schedule 预置唤醒；重名时先注册者胜（文件优先于内置的顺序保证）。
func TestRegisterFilesRegistersCustomBot(t *testing.T) {
	dir := t.TempDir()
	writeBotFile(t, dir, "dep-watcher.md", sampleDepBot)
	m := NewBotManager(newBotScriptRunner())
	defer m.StopAll()
	m.RegisterFiles(dir)
	st := m.Status()
	if len(st) != 1 {
		t.Fatalf("registered = %d, want 1", len(st))
	}
	if st[0].Schedule != "every:30m" {
		t.Fatalf("schedule = %q", st[0].Schedule)
	}
	if st[0].NextWake.Before(time.Now()) {
		t.Fatalf("next wake %v in the past", st[0].NextWake)
	}
	// 再注册内置阵容：同名 coder/lead/reviewer 都不冲突（文件叫
	// dep-watcher），全部共存。
	m.RegisterDefaults()
	if got := len(m.Status()); got != 4 {
		t.Fatalf("after defaults: %d bots, want 4", got)
	}
}

// TestRegisterFilesFirstWins：已注册同名 bot 时文件被跳过（先注册者胜，
// 保证「文件先于内置」的覆盖语义不会被反向击穿）。
func TestRegisterFilesFirstWins(t *testing.T) {
	dir := t.TempDir()
	writeBotFile(t, dir, "coder.md", "---\nidentity: 假 coder\n---\n冒名顶替。\n")
	m := NewBotManager(newBotScriptRunner())
	defer m.StopAll()
	// 先注册一个真 coder（模拟内置先到的场景）。
	if err := m.Register(&BotDef{Agent: AgentDef{Name: "coder"}, Identity: "内置"}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	m.RegisterFiles(dir)
	for _, st := range m.Status() {
		if st.Name == "coder" && st.Identity != "内置" {
			t.Fatalf("file definition overrode a registered bot: %+v", st)
		}
	}
}

// TestBotDefaultDirsContainIbots：默认目录包含 ~/.icode/ibots 与
// <proj>/.icode/ibots 路径段（存在与否不影响——Load 静默跳过）。
func TestBotDefaultDirsContainIbots(t *testing.T) {
	dirs := BotDefaultDirs()
	var home, proj bool
	for _, d := range dirs {
		norm := filepath.ToSlash(d)
		if strings.HasSuffix(norm, ".icode/ibots") {
			if strings.Contains(norm, "/.icode/ibots") && !strings.Contains(norm, "icode/.icode") {
				home = home || true
			}
			proj = proj || strings.HasSuffix(norm, "/.icode/ibots")
		}
	}
	if !home {
		t.Fatalf("no ~/.icode/ibots entry in %v", dirs)
	}
	if !proj {
		t.Fatalf("no project .icode/ibots entry in %v", dirs)
	}
}
