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

// hangingProvider opens a ChatStream that never emits an event and only
// closes when its ctx is cancelled — the shape of a stuck model stream, so
// tests can hold a turn in flight for as long as they need.
type hangingProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *hangingProvider) Name() string { return "fake" }
func (p *hangingProvider) ListModels() []types.ModelInfo {
	return []types.ModelInfo{{ID: "fake-model", Provider: "fake", MaxOutputTokens: 8192}}
}
func (p *hangingProvider) ChatStream(ctx context.Context, req types.ChatRequest) (<-chan types.StreamEvent, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	ch := make(chan types.StreamEvent)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}
func (p *hangingProvider) Chat(ctx context.Context, req types.ChatRequest) (*types.Message, error) {
	return &types.Message{Role: types.RoleAssistant, Content: "hang"}, nil
}
func (p *hangingProvider) Health(ctx context.Context) error { return nil }
func (p *hangingProvider) SupportsCache() bool              { return true }

// TestConcurrentSendSameSession_StopStopsAllTurns is the concurrency
// regression for the stopFns overwrite bug: stopFns used to be keyed by
// session id, so two concurrent Sends to ONE session overwrote each other's
// cancel func — Stop killed only the newest turn, and the first turn's
// cleanup deleted the second turn's entry. Now every turn registers its own
// cancel under a per-turn key; Stop must cancel BOTH turns, each stream must
// end with exactly one interrupt notice, and no cancel entry may leak.
// Run under -race this also pins the map access discipline.
func TestConcurrentSendSameSession_StopStopsAllTurns(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	p := &hangingProvider{}
	st := session.NewStore()
	e := NewEngine(&fakeRegistry{prov: p}, st, nil)
	sess := &types.Session{ID: "conc-sess", ModelID: "fake-model"}
	if err := st.Create(sess); err != nil {
		t.Fatalf("create session: %v", err)
	}

	ctx := context.Background()
	out1, err := e.Send(ctx, sess.ID, "第一回合")
	if err != nil {
		t.Fatalf("send 1: %v", err)
	}
	out2, err := e.Send(ctx, sess.ID, "第二回合")
	if err != nil {
		t.Fatalf("send 2: %v", err)
	}

	// Wait until BOTH turns have registered their cancel funcs: Stop only
	// reaches turns that are already in flight, so stopping earlier would
	// race the second Send's registration.
	waitFor := func(desc string, want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			e.mu.Lock()
			n := len(e.stopFns)
			e.mu.Unlock()
			if n == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: registered=%d, want %d", desc, n, want)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	waitFor("two concurrent turns never registered", 2)

	e.Stop(sess.ID)

	var wg sync.WaitGroup
	var mu sync.Mutex
	interrupts := map[int]int{}
	streams := []<-chan types.StreamEvent{out1, out2}
	for i, out := range streams {
		wg.Add(1)
		go func(i int, out <-chan types.StreamEvent) {
			defer wg.Done()
			for ev := range out {
				if ev.Type == types.EventSystem && strings.Contains(ev.Content, "已中断生成") {
					mu.Lock()
					interrupts[i]++
					mu.Unlock()
				}
			}
		}(i, out)
	}
	finished := make(chan struct{})
	go func() {
		wg.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("both turns must end after Stop")
	}
	for i := 0; i < 2; i++ {
		if interrupts[i] != 1 {
			t.Fatalf("stream %d: expected exactly one interrupt notice, got %d", i+1, interrupts[i])
		}
	}

	// Both turn goroutines deregister their own per-turn key on exit.
	waitFor("turn cancel funcs leaked after Stop", 0)

	p.mu.Lock()
	calls := p.calls
	p.mu.Unlock()
	if calls != 2 {
		t.Fatalf("expected 2 model streams (one per turn), got %d", calls)
	}
}
