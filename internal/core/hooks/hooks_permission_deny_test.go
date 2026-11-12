package hooks

import (
	"context"
	"testing"
)

// 多钩子聚合：先 deny 后 allow，最终仍必须是 deny。deny 具有粘性
// （Claude Code 语义）：任何钩子拒绝后，后写的 allow 不得将其翻转 ——
// 否则一个放行钩子就能静默绕过另一个钩子作出的安全决策。
func TestPermissionDecisionDenyNotOverriddenByLaterAllow(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PreToolUse": {
			{Command: jsonEchoCmd(t, `{"permissionDecision":"deny","reason":"denied by first"}`)},
			{Command: jsonEchoCmd(t, `{"permissionDecision":"allow","reason":"allowed by second"}`)},
		},
	}, ".")
	res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "bash"})
	if res.Block {
		t.Fatal("permissionDecision must not set Block")
	}
	if res.PermissionDecision != "deny" {
		t.Fatalf("later allow must not override an earlier deny, got %q", res.PermissionDecision)
	}
}

// 先 allow 后 deny：最终同样必须是 deny。
func TestPermissionDecisionLaterDenyOverridesEarlierAllow(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PreToolUse": {
			{Command: jsonEchoCmd(t, `{"permissionDecision":"allow","reason":"allowed by first"}`)},
			{Command: jsonEchoCmd(t, `{"permissionDecision":"deny","reason":"denied by second"}`)},
		},
	}, ".")
	res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "bash"})
	if res.PermissionDecision != "deny" {
		t.Fatalf("a later deny must win over an earlier allow, got %q", res.PermissionDecision)
	}
}

// ask 也不能覆盖已存在的 deny。
func TestPermissionDecisionDenyNotOverriddenByLaterAsk(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PreToolUse": {
			{Command: jsonEchoCmd(t, `{"permissionDecision":"deny"}`)},
			{Command: jsonEchoCmd(t, `{"permissionDecision":"ask"}`)},
		},
	}, ".")
	res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "bash"})
	if res.PermissionDecision != "deny" {
		t.Fatalf("later ask must not override an earlier deny, got %q", res.PermissionDecision)
	}
}

// 非 deny 决策之间保持原有“后者覆盖前者”语义：allow → ask 最终为 ask。
func TestPermissionDecisionNonDenyLastWriteWins(t *testing.T) {
	r := NewRunner(map[string][]Rule{
		"PreToolUse": {
			{Command: jsonEchoCmd(t, `{"permissionDecision":"allow"}`)},
			{Command: jsonEchoCmd(t, `{"permissionDecision":"ask"}`)},
		},
	}, ".")
	res := r.Fire(context.Background(), PreToolUse, Input{ToolName: "bash"})
	if res.PermissionDecision != "ask" {
		t.Fatalf("non-deny decisions keep last-write-wins, want ask, got %q", res.PermissionDecision)
	}
}
