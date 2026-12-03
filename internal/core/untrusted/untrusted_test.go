package untrusted

import (
	"strings"
	"testing"

	"github.com/ponygates/icode/internal/types"
)

func TestFenceToolOutputsWrapsEveryToolResult(t *testing.T) {
	in := []types.Message{
		{Role: types.RoleUser, Content: "user text"},
		{Role: types.RoleAssistant, Content: "assistant text"},
		{Role: types.RoleTool, ToolID: "t1", Content: "command output"},
		{Role: types.RoleTool, ToolID: "t2", Content: "file contents"},
	}
	got := FenceToolOutputs(in)

	for i, m := range got {
		if m.Role != types.RoleTool {
			if strings.Contains(m.Content, Open) {
				t.Fatalf("message %d (role %s) must not be fenced", i, m.Role)
			}
			continue
		}
		if !strings.HasPrefix(m.Content, Open) || !strings.HasSuffix(m.Content, Close) {
			t.Fatalf("tool message %d not fenced: %q", i, m.Content)
		}
	}
	// 输入切片不可变。
	if in[2].Content != "command output" {
		t.Fatalf("input slice mutated: %q", in[2].Content)
	}
}

func TestFenceToolOutputsIdempotent(t *testing.T) {
	fenced := Open + "\nalready fenced\n" + Close
	in := []types.Message{
		{Role: types.RoleTool, Content: "raw"},
		{Role: types.RoleTool, Content: fenced},
	}
	got := FenceToolOutputs(in)
	want := Open + "\nraw\n" + Close
	if got[0].Content != want {
		t.Fatalf("first = %q, want %q", got[0].Content, want)
	}
	if got[1].Content != fenced {
		t.Fatalf("already-fenced content changed: %q", got[1].Content)
	}
	// 双重包裹后内容不再变化。
	again := FenceToolOutputs(got)
	if again[0].Content != want {
		t.Fatalf("re-fencing changed content: %q", again[0].Content)
	}
}

func TestFenceToolOutputsNoCopyWithoutTools(t *testing.T) {
	in := []types.Message{{Role: types.RoleUser, Content: "hi"}}
	got := FenceToolOutputs(in)
	if len(got) != 1 {
		t.Fatalf("len = %d", len(got))
	}
	// 无需包裹时直接返回原切片（零拷贝快速路径）。
	if &got[0] != &in[0] {
		t.Fatal("expected the same backing array when no wrapping is needed")
	}
}

func TestPolicyBlockDeclaresFence(t *testing.T) {
	for _, want := range []string{"UNTRUSTED CONTENT", Open, Close} {
		if !strings.Contains(PolicyBlock, want) {
			t.Fatalf("PolicyBlock missing %q", want)
		}
	}
}
