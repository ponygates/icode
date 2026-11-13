package conversation

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/core/session"
	"github.com/ponygates/icode/internal/types"
)

// scriptedStream is one provider's scripted response: the events are emitted
// on every ChatStream call, in order, then the channel closes.
type scriptedStream struct {
	name    string
	modelID string
	events  []types.StreamEvent
	calls   int
	mu      sync.Mutex
}

func (p *scriptedStream) Name() string { return p.name }
func (p *scriptedStream) ListModels() []types.ModelInfo {
	return []types.ModelInfo{{ID: p.modelID, Provider: p.name, MaxOutputTokens: 8192}}
}
func (p *scriptedStream) ChatStream(ctx context.Context, req types.ChatRequest) (<-chan types.StreamEvent, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	ch := make(chan types.StreamEvent, len(p.events)+1)
	go func() {
		defer close(ch)
		for _, ev := range p.events {
			select {
			case ch <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}
func (p *scriptedStream) Chat(ctx context.Context, req types.ChatRequest) (*types.Message, error) {
	return &types.Message{Role: types.RoleAssistant, Content: "ok"}, nil
}
func (p *scriptedStream) Health(ctx context.Context) error { return nil }
func (p *scriptedStream) SupportsCache() bool              { return false }
func (p *scriptedStream) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// multiRegistry resolves a fixed set of providers by model ID.
type multiRegistry struct {
	byModel map[string]types.Provider
	models  []types.ModelInfo
}

func (r *multiRegistry) Register(p types.Provider) error                 { return nil }
func (r *multiRegistry) Get(name string) (types.Provider, error)         { return nil, errProviderNotFound }
func (r *multiRegistry) List() []string                                  { return nil }
func (r *multiRegistry) ListAllModels() []types.ModelInfo                { return r.models }
func (r *multiRegistry) RefreshAll(ctx context.Context) []error          { return nil }
func (r *multiRegistry) SetCredentials(name, key, base string) bool      { return false }
func (r *multiRegistry) SetTimeout(name string, sec int) bool            { return false }
func (r *multiRegistry) RegisterCustomModel(m types.ModelInfo, a string) {}
func (r *multiRegistry) RemoveCustomModel(id string)                     {}
func (r *multiRegistry) Deregister(name string)                          {}
func (r *multiRegistry) ResolveModel(modelID string) (types.Provider, types.ModelInfo, error) {
	p, ok := r.byModel[modelID]
	if !ok {
		return nil, types.ModelInfo{}, errModelNotFound
	}
	for _, m := range p.ListModels() {
		if m.ID == modelID {
			return p, m, nil
		}
	}
	return nil, types.ModelInfo{}, errModelNotFound
}

func newMultiRegistry(provs ...types.Provider) *multiRegistry {
	r := &multiRegistry{byModel: map[string]types.Provider{}}
	for _, p := range provs {
		for _, m := range p.ListModels() {
			r.byModel[m.ID] = p
			r.models = append(r.models, m)
		}
	}
	return r
}

// TestMidStreamFallbackAfterErrorWithoutOutput guards the core promise: a
// stream that dies BEFORE producing anything fails over to the next fallback
// model and the turn completes — the user sees a switch notice plus the
// fallback's answer, never an error. The old chain only switched models at
// build time, so a mid-stream drop killed the turn outright.
func TestMidStreamFallbackAfterErrorWithoutOutput(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	primary := &scriptedStream{
		name: "prov-a", modelID: "model-a",
		events: []types.StreamEvent{{Type: types.EventError, Content: "connection reset"}},
	}
	fallback := &scriptedStream{
		name: "prov-b", modelID: "model-b",
		events: []types.StreamEvent{
			{Type: types.EventText, Content: "来自备用模型的回答"},
			{Type: types.EventDone},
		},
	}
	e := NewEngine(newMultiRegistry(primary, fallback), session.NewStore(), nil)
	e.SetFallbackModels([]string{"model-b"})

	sess := &types.Session{ID: "resil-1", ModelID: "model-a"}
	if err := e.sessionSt.Create(sess); err != nil {
		t.Fatalf("create: %v", err)
	}

	out, err := e.Send(context.Background(), sess.ID, "问题")
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	var sawFallbackNotice, sawAnswer, sawError bool
	var answer string
	timeout := time.After(10 * time.Second)
	for ev := range out {
		switch ev.Type {
		case types.EventSystem:
			if strings.Contains(ev.Content, "已切换备用模型") {
				sawFallbackNotice = true
			}
		case types.EventText:
			answer += ev.Content
			sawAnswer = true
		case types.EventError:
			sawError = true
		}
		// The 10s timeout only guards a hang; ranging over out ends naturally.
		_ = timeout
	}

	if sawError {
		t.Fatal("mid-stream error without output was surfaced instead of failing over")
	}
	if !sawFallbackNotice {
		t.Fatal("fallback switch notice missing")
	}
	if !sawAnswer || answer != "来自备用模型的回答" {
		t.Fatalf("fallback answer missing/garbled: %q", answer)
	}
	if primary.callCount() != 1 || fallback.callCount() != 1 {
		t.Fatalf("unexpected stream counts: primary=%d fallback=%d", primary.callCount(), fallback.callCount())
	}
}

// TestMidStreamErrorAfterOutputIsForwarded: once output has been streamed,
// failover would duplicate (and re-bill) what the user already saw — the
// error must be forwarded untouched instead.
func TestMidStreamErrorAfterOutputIsForwarded(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	primary := &scriptedStream{
		name: "prov-a", modelID: "model-a",
		events: []types.StreamEvent{
			{Type: types.EventText, Content: "已生成的部分"},
			{Type: types.EventError, Content: "connection reset"},
		},
	}
	fallback := &scriptedStream{
		name: "prov-b", modelID: "model-b",
		events: []types.StreamEvent{{Type: types.EventText, Content: "不应出现"}},
	}
	e := NewEngine(newMultiRegistry(primary, fallback), session.NewStore(), nil)
	e.SetFallbackModels([]string{"model-b"})

	sess := &types.Session{ID: "resil-2", ModelID: "model-a"}
	if err := e.sessionSt.Create(sess); err != nil {
		t.Fatalf("create: %v", err)
	}

	out, err := e.Send(context.Background(), sess.ID, "问题")
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	var sawError bool
	for ev := range out {
		if ev.Type == types.EventError {
			sawError = true
		}
	}
	if !sawError {
		t.Fatal("error after output was swallowed — consumer-side partial persist depends on it")
	}
	if fallback.callCount() != 0 {
		t.Fatalf("fallback was consulted after output had streamed: calls=%d", fallback.callCount())
	}
}

// TestMidStreamRetryBudgetExhausted: when every candidate dies mid-stream
// with zero output, the retry budget bounds the hopping and the last error
// surfaces — the turn must end, not spin.
func TestMidStreamRetryBudgetExhausted(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	die := func(name, model string) *scriptedStream {
		return &scriptedStream{
			name: name, modelID: model,
			events: []types.StreamEvent{{Type: types.EventError, Content: "503 overloaded"}},
		}
	}
	primary, fb1, fb2 := die("prov-a", "model-a"), die("prov-b", "model-b"), die("prov-c", "model-c")
	e := NewEngine(newMultiRegistry(primary, fb1, fb2), session.NewStore(), nil)
	e.SetFallbackModels([]string{"model-b", "model-c"})

	sess := &types.Session{ID: "resil-3", ModelID: "model-a"}
	if err := e.sessionSt.Create(sess); err != nil {
		t.Fatalf("create: %v", err)
	}

	out, err := e.Send(context.Background(), sess.ID, "问题")
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	var errors int
	for ev := range out {
		if ev.Type == types.EventError {
			errors++
		}
	}
	if errors != 1 {
		t.Fatalf("expected exactly one surfaced error, got %d", errors)
	}
	total := primary.callCount() + fb1.callCount() + fb2.callCount()
	if total > 1+midStreamMaxRetries {
		t.Fatalf("retry budget exceeded: %d stream builds (cap %d)", total, 1+midStreamMaxRetries)
	}
}
