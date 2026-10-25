package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ponygates/icode/internal/core/tool"
	"github.com/ponygates/icode/internal/types"
)

// These tests cover the isolation contract end to end: a sub-agent declared as
// `isolation: worktree` must write into the worktree, never into the user's
// checkout, and its tool failures must reach the model as text.

// --- test doubles -----------------------------------------------------------

type stubRegistry struct {
	provider types.Provider
	model    types.ModelInfo
}

func (s *stubRegistry) Register(types.Provider) error               { return nil }
func (s *stubRegistry) Get(string) (types.Provider, error)          { return s.provider, nil }
func (s *stubRegistry) List() []string                              { return []string{s.model.Provider} }
func (s *stubRegistry) ListAllModels() []types.ModelInfo            { return []types.ModelInfo{s.model} }
func (s *stubRegistry) RefreshAll(context.Context) []error          { return nil }
func (s *stubRegistry) SetCredentials(string, string, string) bool  { return true }
func (s *stubRegistry) SetTimeout(string, int) bool                 { return true }
func (s *stubRegistry) RegisterCustomModel(types.ModelInfo, string) {}
func (s *stubRegistry) RemoveCustomModel(string)                    {}
func (s *stubRegistry) Deregister(string)                           {}
func (s *stubRegistry) ResolveModel(string) (types.Provider, types.ModelInfo, error) {
	return s.provider, s.model, nil
}

// scriptedProvider replays a fixed list of event batches, one per round.
type scriptedProvider struct {
	mu       sync.Mutex
	steps    [][]types.StreamEvent
	calls    int
	requests []types.ChatRequest
}

func (p *scriptedProvider) Name() string                  { return "test" }
func (p *scriptedProvider) ListModels() []types.ModelInfo { return nil }
func (p *scriptedProvider) Health(context.Context) error  { return nil }
func (p *scriptedProvider) SupportsCache() bool           { return false }
func (p *scriptedProvider) Chat(context.Context, types.ChatRequest) (*types.Message, error) {
	return &types.Message{Role: types.RoleAssistant}, nil
}

func (p *scriptedProvider) ChatStream(_ context.Context, req types.ChatRequest) (<-chan types.StreamEvent, error) {
	p.mu.Lock()
	idx := p.calls
	p.calls++
	p.requests = append(p.requests, req)
	p.mu.Unlock()

	var events []types.StreamEvent
	if idx < len(p.steps) {
		events = p.steps[idx]
	} else {
		events = []types.StreamEvent{{
			Type:    types.EventText,
			Content: "done",
		}, {
			Type: types.EventDone,
		}}
	}

	ch := make(chan types.StreamEvent, len(events)+1)
	for _, e := range events {
		ch <- e
	}
	close(ch)
	return ch, nil
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=iCode Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=iCode Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// newTestRepo creates a committed git repository with one tracked file.
func newTestRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "init")
	return dir
}

func testModel() types.ModelInfo {
	return types.ModelInfo{
		ID:              "test-model",
		Provider:        "test",
		ContextWindow:   8192,
		MaxOutputTokens: 1024,
	}
}

// --- tests ------------------------------------------------------------------

// The regression this locks: an isolated agent's prompt was rewritten to
// mention the worktree, but relative paths still resolved against the process
// cwd — so the "isolated" run edited the user's checkout.
func TestWorktreeIsolationKeepsWritesOutOfTheRepo(t *testing.T) {
	repo := newTestRepo(t)

	tools := tool.NewRegistry()
	tools.Register(&tool.WriteFileTool{})

	provider := &scriptedProvider{steps: [][]types.StreamEvent{{
		{
			Type: types.EventToolUse,
			ToolCall: &types.LiveToolCall{
				ID:        "call-1",
				Name:      "write_file",
				Arguments: `{"path":"generated.txt","content":"from the agent\n"}`,
			},
		},
		{Type: types.EventDone},
	}, {
		{Type: types.EventText, Content: "wrote it"},
		{Type: types.EventDone},
	}}}

	r := NewRunner(&stubRegistry{provider: provider, model: testModel()}, tools)
	r.SetProjectDir(repo)

	def := &AgentDef{
		Name:      "isolated",
		Model:     "test-model",
		Isolation: "worktree",
		Tools:     []string{"write_file"},
		MaxTokens: 512,
		MaxRounds: 2,
	}

	out, _, err := r.Run(context.Background(), def, "create generated.txt")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if _, statErr := os.Stat(filepath.Join(repo, "generated.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("the user's checkout was modified: generated.txt exists in %s (stat err = %v)", repo, statErr)
	}
	if !strings.Contains(out, "worktree-patch") {
		t.Fatalf("expected the worktree patch in the output, got:\n%s", out)
	}
	if !strings.Contains(out, "generated.txt") {
		t.Fatalf("expected the new file in the patch, got:\n%s", out)
	}
}

// Isolation must fail closed. Falling back to the user's checkout on a
// worktree-creation error is exactly the silent downgrade that makes the
// feature untrustworthy.
func TestWorktreeIsolationFailsClosedOutsideGitRepo(t *testing.T) {
	notARepo := t.TempDir()

	tools := tool.NewRegistry()
	tools.Register(&tool.WriteFileTool{})

	provider := &scriptedProvider{}
	r := NewRunner(&stubRegistry{provider: provider, model: testModel()}, tools)
	r.SetProjectDir(notARepo)

	def := &AgentDef{
		Name:      "isolated",
		Model:     "test-model",
		Isolation: "worktree",
		Tools:     []string{"write_file"},
		MaxRounds: 1,
	}

	if _, _, err := r.Run(context.Background(), def, "do something"); err == nil {
		t.Fatal("expected an error when the worktree cannot be created, got nil")
	}
	if provider.calls != 0 {
		t.Fatalf("provider was called %d times; isolation failure must not run the agent", provider.calls)
	}
}

// A failing tool used to arrive as an empty tool_result, leaving the model with
// nothing to correct. The next request must carry the error text.
func TestToolFailureReachesTheModel(t *testing.T) {
	tools := tool.NewRegistry()
	tools.Register(&tool.ReadFileTool{})

	provider := &scriptedProvider{steps: [][]types.StreamEvent{{
		{
			Type: types.EventToolUse,
			ToolCall: &types.LiveToolCall{
				ID:        "call-1",
				Name:      "read_file",
				Arguments: `{"path":"` + filepath.ToSlash(filepath.Join(t.TempDir(), "missing.txt")) + `"}`,
			},
		},
		{Type: types.EventDone},
	}, {
		{Type: types.EventText, Content: "ok"},
		{Type: types.EventDone},
	}}}

	r := NewRunner(&stubRegistry{provider: provider, model: testModel()}, tools)

	def := &AgentDef{
		Name:      "reader",
		Model:     "test-model",
		Tools:     []string{"read_file"},
		MaxRounds: 2,
	}

	if _, _, err := r.Run(context.Background(), def, "read the missing file"); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if provider.calls < 2 {
		t.Fatalf("provider called %d times, want at least 2", provider.calls)
	}
	for i, m := range provider.requests[1].Messages {
		t.Logf("msg[%d] role=%s toolid=%q content=%q", i, m.Role, m.ToolID, truncateForLog(m.Content, 60))
	}

	// The second request must contain the tool result for call-1, carrying the
	// failure text. Before the fix this message existed but was empty.
	var toolContent string
	var found bool
	for _, m := range provider.requests[1].Messages {
		if m.Role == types.RoleTool && m.ToolID == "call-1" {
			toolContent = m.Content
			found = true
		}
	}
	if !found {
		t.Fatal("no tool_result for call-1 in the follow-up request")
	}
	if strings.TrimSpace(toolContent) == "" {
		t.Fatal("tool_result is empty; the model has nothing to correct")
	}
	if !strings.Contains(toolContent, "Error") {
		t.Fatalf("tool_result does not mention the failure: %q", toolContent)
	}
}

// Reading four different files is normal work, not a loop. This mirrors the
// guard unit test at the runner level so a future refactor cannot silently
// reintroduce per-name counting.
func TestRunnerDoesNotTripOnRepeatedToolWithDifferentArgs(t *testing.T) {
	tools := tool.NewRegistry()
	tools.Register(&tool.WriteFileTool{})

	dir := t.TempDir()
	var calls []*types.LiveToolCall
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		// Marshal rather than concatenate: Windows paths contain backslashes,
		// which are invalid JSON escapes when pasted into a string literal.
		raw, mErr := json.Marshal(map[string]string{
			"path":    filepath.Join(dir, name),
			"content": "x",
		})
		if mErr != nil {
			t.Fatal(mErr)
		}
		calls = append(calls, &types.LiveToolCall{
			ID:        "call-" + name,
			Name:      "write_file",
			Arguments: string(raw),
		})
	}

	events := make([]types.StreamEvent, 0, len(calls)+1)
	for _, c := range calls {
		events = append(events, types.StreamEvent{Type: types.EventToolUse, ToolCall: c})
	}
	events = append(events, types.StreamEvent{Type: types.EventDone})

	provider := &scriptedProvider{steps: [][]types.StreamEvent{
		events,
		{{Type: types.EventText, Content: "all written"}, {Type: types.EventDone}},
	}}

	r := NewRunner(&stubRegistry{provider: provider, model: testModel()}, tools)
	def := &AgentDef{Name: "writer", Model: "test-model", Tools: []string{"write_file"}, MaxRounds: 3}

	dbgCtx := tool.WithProgress(context.Background(), func(msg string) { t.Logf("progress: %s", msg) })
	out, _, err := r.Run(dbgCtx, def, "write four files")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.Contains(out, "repeated identical tool calls") {
		t.Fatalf("four distinct writes were treated as a doom loop:\n%s", out)
	}
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s was not written: %v", name, err)
		}
	}
}

func truncateForLog(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
