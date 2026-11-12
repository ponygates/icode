package hooks

import (
	"context"
	"runtime"
	"testing"

	"github.com/ponygates/icode/internal/config"
	"gopkg.in/yaml.v3"
)

// failCmd is a cross-platform shell command that exits non-zero (a hook
// "failure" in the onFailure sense).
func failCmd() string {
	if runtime.GOOS == "windows" {
		return "exit /b 1"
	}
	return "exit 1"
}

// TestRulesFromConfigCarriesOnFailure guards the 配置 → 运行 链路: a YAML
// config carrying onFailure: block must reach the Runner-side Rule so a
// failing hook actually blocks the tool call (the field used to be dropped
// by RulesFromConfig, silently ignoring the user's setting).
func TestRulesFromConfigCarriesOnFailure(t *testing.T) {
	var cfg config.Config
	doc := "hooks:\n" +
		"  PreToolUse:\n" +
		"    - matcher: write_file\n" +
		"      command: " + failCmd() + "\n" +
		"      timeout: 15\n" +
		"      onFailure: block\n"
	if err := yaml.Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatalf("unmarshal config yaml: %v", err)
	}
	if len(cfg.Hooks["PreToolUse"]) != 1 {
		t.Fatalf("expected 1 config rule, got %+v", cfg.Hooks)
	}
	if got := cfg.Hooks["PreToolUse"][0].OnFailure; got != "block" {
		t.Fatalf("config.HookRule.OnFailure not parsed from yaml, got %q", got)
	}

	rules := RulesFromConfig(cfg.Hooks)
	list := rules["PreToolUse"]
	if len(list) != 1 {
		t.Fatalf("expected 1 converted rule, got %d", len(list))
	}
	rule := list[0]
	if rule.OnFailure != "block" || rule.Matcher != "write_file" || rule.Timeout != 15 {
		t.Fatalf("rule fields lost in conversion: %+v", rule)
	}

	// 端到端：转换后的 Runner 必须真正执行 onFailure:"block" 语义。
	res := NewRunner(rules, ".").Fire(context.Background(), PreToolUse, Input{ToolName: "write_file"})
	if !res.Block {
		t.Fatal("onFailure: block must reach the runner: a failing hook must block the tool call")
	}
}

// TestRulesFromConfigKeepsLegacyDefault: without onFailure the converted
// rule keeps the legacy advisory contract (failure must NOT block).
func TestRulesFromConfigKeepsLegacyDefault(t *testing.T) {
	var cfg config.Config
	doc := "hooks:\n" +
		"  PreToolUse:\n" +
		"    - matcher: write_file\n" +
		"      command: " + failCmd() + "\n"
	if err := yaml.Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatalf("unmarshal config yaml: %v", err)
	}
	rules := RulesFromConfig(cfg.Hooks)
	list := rules["PreToolUse"]
	if len(list) != 1 || list[0].OnFailure != "" {
		t.Fatalf("expected empty OnFailure after conversion, got %+v", list)
	}
	res := NewRunner(rules, ".").Fire(context.Background(), PreToolUse, Input{ToolName: "write_file"})
	if res.Block {
		t.Fatal("legacy contract broken: advisory failure must not block")
	}
}

// TestRulesFromConfigEmpty: the empty-config shortcut still yields a usable
// (empty) rule map.
func TestRulesFromConfigEmpty(t *testing.T) {
	rules := RulesFromConfig(nil)
	if rules == nil {
		t.Fatal("RulesFromConfig(nil) must return an empty map, not nil")
	}
	if len(rules) != 0 {
		t.Fatalf("expected empty map, got %+v", rules)
	}
}
