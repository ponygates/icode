package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// forgeRunner 记录生成调用的参数并回放固定输出，测试 /bots create 链路。
type forgeRunner struct {
	out      string
	err      error
	gotDef   *AgentDef
	gotInput string
	gotCtx   context.Context
}

func (f *forgeRunner) Run(ctx context.Context, def *AgentDef, input string) (string, int, error) {
	f.gotCtx = ctx
	f.gotDef = def
	f.gotInput = input
	return f.out, 42, f.err
}

// forgeDoc 是一个合格生成输出的样例：frontmatter（含 name）+ 正文。
const forgeDoc = `---
name: test-bot
identity: 测试伙计
description: 专门写单元测试
wake_keywords: [测试, 单测]
tools: [read_file, grep, glob]
---
你是测试伙计，专门为 Go 代码补单元测试。
只读代码不修改；输出建议的测试用例清单。`

func TestCreateBotHappyPath(t *testing.T) {
	dir := t.TempDir()
	fr := &forgeRunner{out: forgeDoc}
	m := NewBotManager(fr)
	m.DisableWorktrees()

	name, path, err := m.CreateBot(context.Background(), "一个专门写单元测试的 bot", dir)
	if err != nil {
		t.Fatalf("CreateBot = %q, %q, %v", name, path, err)
	}
	if name != "test-bot" {
		t.Fatalf("name = %q, want test-bot", name)
	}
	if path != filepath.Join(dir, "test-bot.md") {
		t.Fatalf("path = %q", path)
	}
	// 文件内容就是生成输出本身（无围栏时原样落盘）。
	data, err := os.ReadFile(path)
	if err != nil || string(data) != forgeDoc {
		t.Fatalf("file content = %q, err = %v", string(data), err)
	}
	// 已入群：花名册可见。
	if !strings.Contains(m.RosterSummary("test-bot"), "test-bot") {
		t.Fatalf("roster missing test-bot: %q", m.RosterSummary("test-bot"))
	}
	// 生成器拿到的是无工具、单轮的子代理定义。
	if fr.gotDef.Name != "ibot-forge" {
		t.Fatalf("gen def name = %q", fr.gotDef.Name)
	}
	if len(fr.gotDef.Tools) == 0 {
		t.Fatal("gen def Tools must be a non-empty placeholder (empty = ALL tools)")
	}
	if fr.gotDef.MaxRounds != 1 {
		t.Fatalf("gen def MaxRounds = %d, want 1", fr.gotDef.MaxRounds)
	}
	if !strings.Contains(fr.gotInput, "一个专门写单元测试的 bot") {
		t.Fatalf("gen input = %q", fr.gotInput)
	}
}

func TestCreateBotStripsCodeFence(t *testing.T) {
	dir := t.TempDir()
	fenced := "```markdown\n" + forgeDoc + "\n```\n顺手补充：这个 bot 很好用。"
	m := NewBotManager(&forgeRunner{out: fenced})
	m.DisableWorktrees()

	name, path, err := m.CreateBot(context.Background(), "写单测的 bot", dir)
	if err != nil {
		t.Fatalf("CreateBot err = %v", err)
	}
	if name != "test-bot" {
		t.Fatalf("name = %q", name)
	}
	data, _ := os.ReadFile(path)
	if string(data) != forgeDoc {
		t.Fatalf("fenced content leaked: %q", string(data))
	}
}

func TestCreateBotRefusesOverwrite(t *testing.T) {
	dir := t.TempDir()
	m := NewBotManager(&forgeRunner{out: forgeDoc})
	m.DisableWorktrees()

	if _, _, err := m.CreateBot(context.Background(), "写单测的 bot", dir); err != nil {
		t.Fatalf("first create: %v", err)
	}
	// 第二次同名：文件已在，必须拒绝且不得改写字节。
	_, _, err := m.CreateBot(context.Background(), "写单测的 bot", dir)
	if err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("second create err = %v, want 已存在", err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "test-bot.md"))
	if string(data) != forgeDoc {
		t.Fatal("existing file was overwritten")
	}
}

func TestCreateBotRejectsGarbage(t *testing.T) {
	cases := map[string]string{
		"无 frontmatter":   "你就是个测试 bot，好好干活。",
		"frontmatter 未闭合": "---\nname: broken\nidentity: 半成品",
		"name 非法":         "---\nname: 坏 名 字!\n---\n你是谁。",
		"name 缺失":         "---\nidentity: 没名字\n---\n你是谁。",
		"name 太长":         "---\nname: " + strings.Repeat("a", 25) + "\n---\n你是谁。",
		"正文为空":           "---\nname: empty\n---\n",
	}
	for label, out := range cases {
		dir := t.TempDir()
		m := NewBotManager(&forgeRunner{out: out})
		m.DisableWorktrees()
		name, path, err := m.CreateBot(context.Background(), "随便", dir)
		if err == nil {
			t.Fatalf("%s: expected error, got name=%q path=%q", label, name, path)
		}
		// 垃圾输出不能留下任何文件（复核失败的文件也要当场删掉）。
		ents, _ := os.ReadDir(dir)
		if len(ents) != 0 {
			t.Fatalf("%s: leftover files: %v", label, ents)
		}
	}
}

func TestCreateBotValidatesInput(t *testing.T) {
	m := NewBotManager(&forgeRunner{})
	if _, _, err := m.CreateBot(context.Background(), "   ", t.TempDir()); err == nil {
		t.Fatal("empty desc must fail")
	}
	if _, _, err := m.CreateBot(context.Background(), strings.Repeat("长", 2001), t.TempDir()); err == nil {
		t.Fatal("overlong desc must fail")
	}
}

func TestCreateBotAlreadyInGroup(t *testing.T) {
	dir := t.TempDir()
	// 第一次生成入群成功（唯一成员自动成为主 bot）。
	m := NewBotManager(&forgeRunner{out: forgeDoc})
	m.DisableWorktrees()
	if _, _, err := m.CreateBot(context.Background(), "写单测的 bot", dir); err != nil {
		t.Fatalf("first create: %v", err)
	}
	// 再造一个伙伴，test-bot 不再是唯一成员；把主 bot 切给它后移除
	// test-bot（定义文件保留在磁盘上）。
	helper := strings.Replace(forgeDoc, "name: test-bot", "name: helper", 1)
	// 把 helper 定义写盘再加入，之后把主 bot 切给它。
	helperPath := filepath.Join(dir, "helper.md")
	if err := os.WriteFile(helperPath, []byte(helper), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AddBot(helperPath); err != nil {
		t.Fatalf("add helper: %v", err)
	}
	if err := m.SetLeader("helper"); err != nil {
		t.Fatalf("set leader: %v", err)
	}
	if err := m.RemoveBot("test-bot"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	// 文件仍在磁盘上：再次 create 同名必须报"已存在"，错误里带路径。
	_, path, err := m.CreateBot(context.Background(), "写单测的 bot", dir)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "test-bot.md")) {
		t.Fatalf("err = %v, want it to mention the existing path", err)
	}
	_ = path
}

func TestExtractForgeDoc(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{forgeDoc, forgeDoc},
		{"```markdown\n" + forgeDoc + "\n```", forgeDoc},
		{"```\n" + forgeDoc + "\n```\n后记", forgeDoc},
		{"前置说明\n```yaml\n" + forgeDoc + "\n```", forgeDoc},
		{"  " + forgeDoc + "  ", forgeDoc},
	}
	for _, c := range cases {
		if got := extractForgeDoc(c.in); got != c.want {
			t.Errorf("extractForgeDoc(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
