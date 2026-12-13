package conversation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/core/prefmem"
	"github.com/ponygates/icode/internal/core/skills"
)

// writeSkillDir writes <dir>/<name>/SKILL.md with the given frontmatter body
// and returns the registry root.
func writeSkillDir(t *testing.T, dir, name, body string) {
	t.Helper()
	skillDir := filepath.Join(dir, name)
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

// TestCustomSystemPromptKeepsSkillIndexAndPrefs is the regression for the
// silent-skip bug: buildBaseSystemPrompt's custom-prompt branch used to
// return early and never append the skill index or the remembered
// preferences, so a user-configured system prompt quietly disabled skill
// discovery and preference memory. Both must ride after the custom text,
// exactly as in the default branch.
func TestCustomSystemPromptKeepsSkillIndexAndPrefs(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	dir := t.TempDir()
	writeSkillDir(t, dir, "my-skill",
		"---\nname: my-skill\ndescription: does a thing well\n---\nDo the thing.\n")

	e := newTestEngine()
	e.SetSkillsRegistry(skills.Load(dir))
	e.SetSystemPrompt("你是自定义助手")

	prompt := e.buildSystemPrompt("sess-custom")
	if !strings.Contains(prompt, "你是自定义助手") {
		t.Fatalf("custom system prompt missing from build:\n%s", prompt)
	}
	if !strings.Contains(prompt, "## Available Skills") {
		t.Fatalf("skill index missing from custom-prompt build:\n%s", prompt)
	}
	if !strings.Contains(prompt, "my-skill") {
		t.Fatalf("skill name missing from custom-prompt build:\n%s", prompt)
	}

	// Preference memory must also survive the custom branch.
	e.SetPreferenceMemory(prefmem.New(prefmem.Options{}))
	e.PreferenceMemory().Remember("优先用简体中文回复")
	prompt = e.buildSystemPrompt("sess-custom")
	if !strings.Contains(prompt, "优先用简体中文回复") {
		t.Fatalf("remembered preference missing from custom-prompt build:\n%s", prompt)
	}
}

// TestDefaultSystemPromptStillHasSkillIndex pins the default branch: the
// extraction of appendSkillIndexAndPrefs must not change its behaviour.
func TestDefaultSystemPromptStillHasSkillIndex(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	dir := t.TempDir()
	writeSkillDir(t, dir, "def-skill",
		"---\nname: def-skill\ndescription: default branch skill\n---\nBody.\n")

	e := newTestEngine()
	e.SetSkillsRegistry(skills.Load(dir))

	prompt := e.buildSystemPrompt("sess-default")
	if !strings.Contains(prompt, "You are iCode") {
		t.Fatalf("default base prompt missing:\n%s", prompt)
	}
	if !strings.Contains(prompt, "## Available Skills") || !strings.Contains(prompt, "def-skill") {
		t.Fatalf("default branch lost the skill index:\n%s", prompt)
	}
}

// TestResidentPromptContextIsQBotGrade：常驻 bot 的上下文必须和主助手
// 一样包含工作目录、环境、技能索引、MCP 说明与偏好；否则 iBot 工具虽
// 在手，却不知道自己能用哪些技能、该遵守哪些项目约束。
func TestResidentPromptContextIsQBotGrade(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	dir := t.TempDir()
	writeSkillDir(t, dir, "resident-skill",
		"---\nname: resident-skill\ndescription: resident-only skill\n---\nBody.\n")

	e := newTestEngine()
	e.SetSkillsRegistry(skills.Load(dir))
	e.SetMCPInstructions([]string{"[files] read before write"})
	e.SetPreferenceMemory(prefmem.New(prefmem.Options{}))
	e.PreferenceMemory().Remember("优先用简体中文回复")

	prompt := e.residentPromptContext(`E:\repo\wt\coder`, "coder")
	for _, want := range []string{
		"## RESIDENT AGENT CONTEXT",
		"Execution directory: E:\\repo\\wt\\coder",
		"## ENVIRONMENT",
		"## Available Skills",
		"resident-skill",
		"MCP SERVER NOTES",
		"[files] read before write",
		"优先用简体中文回复",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("resident context missing %q:\n%s", want, prompt)
		}
	}
}
