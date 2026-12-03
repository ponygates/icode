package conversation

import (
	"context"
	"errors"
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

// waitForStopFns polls the engine's stopFns count until it reaches want or
// the deadline passes — Stop only reaches turns that already registered, so
// tests must observe registration before stopping.
func waitForStopFns(t *testing.T, e *Engine, desc string, want int) {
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

// TestSendSameSession_SecondGetsBusy is the regression for the per-session
// in-flight guard: two concurrent turns in ONE session used to interleave
// appendPersisted / foldVolatileLocked on the same optimizer and corrupt
// turn boundaries (multi-surface takeover — CLI + desktop + VS Code on one
// roaming session — made it a product path). Now the second Send fails fast
// with ErrSessionBusy, the server maps it to HTTP 409, and once the first
// turn ends (Stop or natural completion) the session admits the next Send.
func TestSendSameSession_SecondGetsBusy(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	p := &hangingProvider{}
	st := session.NewStore()
	e := NewEngine(&fakeRegistry{prov: p}, st, nil)
	sess := &types.Session{ID: "busy-sess", ModelID: "fake-model"}
	if err := st.Create(sess); err != nil {
		t.Fatalf("create session: %v", err)
	}

	ctx := context.Background()
	out1, err := e.Send(ctx, sess.ID, "第一回合")
	if err != nil {
		t.Fatalf("send 1: %v", err)
	}
	// The first turn is now hanging in flight — a second Send to the SAME
	// session must fail fast with the sentinel, not interleave.
	_, err = e.Send(ctx, sess.ID, "第二回合")
	if !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("second send to busy session: got %v, want ErrSessionBusy", err)
	}

	e.Stop(sess.ID)
	// Exactly one interrupt notice on the surviving stream.
	interrupts := 0
	for ev := range out1 {
		if ev.Type == types.EventSystem && strings.Contains(ev.Content, "已中断生成") {
			interrupts++
		}
	}
	if interrupts != 1 {
		t.Fatalf("stream 1: expected exactly one interrupt notice, got %d", interrupts)
	}
	waitForStopFns(t, e, "turn cancel func leaked after Stop", 0)

	// The in-flight mark must be released: the session accepts a new turn
	// immediately after the previous one was stopped.
	p.mu.Lock()
	before := p.calls
	p.mu.Unlock()
	out2, err := e.Send(ctx, sess.ID, "停止后再发")
	if err != nil {
		t.Fatalf("send after stop (lock must be released): %v", err)
	}
	e.Stop(sess.ID)
	for range out2 {
	}
	p.mu.Lock()
	after := p.calls
	p.mu.Unlock()
	if after != before+1 {
		t.Fatalf("expected a fresh model stream after release, calls %d -> %d", before, after)
	}
}

// TestConcurrentSendTwoSessions_StopStopsOnlyTarget pins the per-turn-key
// discipline across sessions: concurrent turns in DIFFERENT sessions each
// register their own cancel func, Stop(A) cancels only A's turns, B keeps
// streaming until its own Stop, and every entry deregisters on exit. Under
// -race this also pins the map access discipline.
func TestConcurrentSendTwoSessions_StopStopsOnlyTarget(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	p := &hangingProvider{}
	st := session.NewStore()
	e := NewEngine(&fakeRegistry{prov: p}, st, nil)
	sessA := &types.Session{ID: "conc-a", ModelID: "fake-model"}
	sessB := &types.Session{ID: "conc-b", ModelID: "fake-model"}
	for _, s := range []*types.Session{sessA, sessB} {
		if err := st.Create(s); err != nil {
			t.Fatalf("create session: %v", err)
		}
	}

	ctx := context.Background()
	outA, err := e.Send(ctx, sessA.ID, "A 的回合")
	if err != nil {
		t.Fatalf("send A: %v", err)
	}
	outB, err := e.Send(ctx, sessB.ID, "B 的回合")
	if err != nil {
		t.Fatalf("send B: %v", err)
	}
	waitForStopFns(t, e, "two concurrent turns never registered", 2)

	// Stop only session A: B's turn must survive.
	e.Stop(sessA.ID)

	countInterrupts := func(out <-chan types.StreamEvent) (int, bool) {
		n := 0
		closed := false
		for {
			select {
			case ev, ok := <-out:
				if !ok {
					closed = true
					return n, closed
				}
				if ev.Type == types.EventSystem && strings.Contains(ev.Content, "已中断生成") {
					n++
				}
			case <-time.After(2 * time.Second):
				// B must still be streaming: its provider channel only
				// closes on ctx cancellation, so silence here means alive.
				return n, false
			}
		}
	}
	nA, closedA := countInterrupts(outA)
	if closedA != true || nA != 1 {
		t.Fatalf("stream A: expected closed with 1 interrupt, got closed=%v interrupts=%d", closedA, nA)
	}
	nB, closedB := countInterrupts(outB)
	if closedB || nB != 0 {
		t.Fatalf("stream B must survive Stop(A): closed=%v interrupts=%d", closedB, nB)
	}

	// One entry remains (B's), and stopping B drains the map to zero.
	waitForStopFns(t, e, "B's cancel func lost by Stop(A)", 1)
	e.Stop(sessB.ID)
	nB2, closedB2 := countInterrupts(outB)
	if closedB2 != true || nB2 != 1 {
		t.Fatalf("stream B after Stop(B): expected closed with 1 interrupt, got closed=%v interrupts=%d", closedB2, nB2)
	}
	waitForStopFns(t, e, "turn cancel funcs leaked after Stop", 0)

	p.mu.Lock()
	calls := p.calls
	p.mu.Unlock()
	if calls != 2 {
		t.Fatalf("expected 2 model streams (one per turn), got %d", calls)
	}
}
