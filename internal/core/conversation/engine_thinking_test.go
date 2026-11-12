package conversation

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/core/session"
	"github.com/ponygates/icode/internal/types"
)

// thinkingProvider streams an extended-thinking turn: thinking text, its
// cryptographic signature, then a normal completion — the Anthropic shape
// for a thinking reply.
type thinkingProvider struct{}

func (p *thinkingProvider) Name() string { return "fake-thinking" }
func (p *thinkingProvider) ListModels() []types.ModelInfo {
	return []types.ModelInfo{{ID: "fake-model", Provider: "fake-thinking", MaxOutputTokens: 8192}}
}
func (p *thinkingProvider) ChatStream(ctx context.Context, req types.ChatRequest) (<-chan types.StreamEvent, error) {
	ch := make(chan types.StreamEvent, 4)
	go func() {
		defer close(ch)
		ch <- types.StreamEvent{Type: types.EventThinking, Content: "先分析问题"}
		ch <- types.StreamEvent{Type: types.EventThinking, Signature: "sig-123"}
		ch <- types.StreamEvent{Type: types.EventText, Content: "答案是 42。"}
		ch <- types.StreamEvent{Type: types.EventDone, Meta: types.StreamMeta{FinishReason: "end_turn"}}
	}()
	return ch, nil
}
func (p *thinkingProvider) Chat(ctx context.Context, req types.ChatRequest) (*types.Message, error) {
	return &types.Message{Role: types.RoleAssistant, Content: "ok"}, nil
}
func (p *thinkingProvider) Health(ctx context.Context) error { return nil }
func (p *thinkingProvider) SupportsCache() bool              { return false }

// TestSendAggregatesThinkingIntoPersistedMessage guards the engine-side
// thinking aggregation: providers stream reasoning as EventThinking (content
// chunks + a signature), and the engine must fold both into the persisted
// assistant message — Message.Thinking and Message.ThinkingSignature — so a
// thinking + tool_use turn can be replayed verbatim on the follow-up request
// (Anthropic rejects the request without the signed block).
func TestSendAggregatesThinkingIntoPersistedMessage(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	p := &thinkingProvider{}
	st := session.NewStore()
	e := NewEngine(&fakeRegistry{prov: p}, st, nil)
	sess := &types.Session{ID: "think-sess", ModelID: "fake-model"}
	if err := st.Create(sess); err != nil {
		t.Fatalf("create session: %v", err)
	}

	out, err := e.Send(context.Background(), sess.ID, "提问")
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	var sawThinkingUI bool
	timeout := time.After(10 * time.Second)
consume:
	for {
		select {
		case ev, ok := <-out:
			if !ok {
				break consume
			}
			if ev.Type == types.EventThinking {
				sawThinkingUI = true
			}
		case <-timeout:
			t.Fatal("stream did not close within 10s")
		}
	}

	if !sawThinkingUI {
		t.Fatal("thinking events were not forwarded to the UI stream")
	}

	// The persisted assistant message must carry the aggregated thinking and
	// its signature — the follow-up request replays them to the provider.
	updated, err := st.Get(sess.ID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	var found bool
	for _, m := range updated.Messages {
		if m.Role != types.RoleAssistant {
			continue
		}
		if strings.Contains(m.Content, "42") {
			if m.Thinking != "先分析问题" {
				t.Fatalf("assistant message lost Thinking: %q", m.Thinking)
			}
			if m.ThinkingSignature != "sig-123" {
				t.Fatalf("assistant message lost ThinkingSignature: %q", m.ThinkingSignature)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("assistant answer message not persisted: %+v", updated.Messages)
	}
}
