package scheduler

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/llm/tokenopt"
	"github.com/ponygates/icode/internal/types"
)

// fakeEngine records what the scheduler does to it. With hang set, Send returns
// a channel nobody ever writes to and never closes — what a provider call
// blocked inside a network read looks like from the scheduler's side.
type fakeEngine struct {
	started   chan struct{}
	startOnce sync.Once
	hang      bool

	mu     sync.Mutex
	sends  int
	forgot []string
}

func (e *fakeEngine) Send(_ context.Context, _, _ string, _ ...[]types.Attachment) (<-chan types.StreamEvent, error) {
	e.mu.Lock()
	e.sends++
	e.mu.Unlock()
	if e.started != nil {
		e.startOnce.Do(func() { close(e.started) })
	}
	ch := make(chan types.StreamEvent)
	if !e.hang {
		close(ch)
	}
	return ch, nil
}

func (e *fakeEngine) SessionStats(string) *tokenopt.Stats { return nil }

func (e *fakeEngine) ForgetSession(id string) {
	e.mu.Lock()
	e.forgot = append(e.forgot, id)
	e.mu.Unlock()
}

func (e *fakeEngine) sendCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sends
}

func (e *fakeEngine) forgotSession(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, got := range e.forgot {
		if got == id {
			return true
		}
	}
	return false
}

// dueTask creates a task and rewinds NextRun so the very next tick fires it.
func dueTask(t *testing.T, s *Scheduler) Task {
	t.Helper()
	task, err := s.Create("loop", "do the thing", "every:1h")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	s.mu.Lock()
	s.tasks[task.ID].NextRun = time.Now().Add(-time.Minute)
	s.mu.Unlock()
	return task
}

// Stop must not wait for a run that is stuck inside a provider call.
//
// The old Stop cancelled the tick loop and then did a blanket wg.Wait(), but the
// run itself was started with context.Background() and a 10-minute budget — so
// closing the app while any automation was mid-run blocked window close for up
// to ten minutes. Runs now derive from the lifecycle context and the consumer
// selects on it, which is what makes cancellation work even when the channel
// never closes.
func TestStopDoesNotWaitForAnUnresponsiveRun(t *testing.T) {
	eng := &fakeEngine{started: make(chan struct{}), hang: true}
	s := New(nil, eng, func() (string, error) { return "auto-sess-1", nil })
	s.tickInterval = 5 * time.Millisecond
	dueTask(t, s)

	s.Start(context.Background())
	select {
	case <-eng.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the tick loop never started a run")
	}

	begin := time.Now()
	s.Stop()
	if d := time.Since(begin); d > 2*time.Second {
		t.Fatalf("Stop took %s with a stuck run: cancellation is not reaching the consumer", d)
	}
}

// Every scheduled run uses a throwaway session, so the engine state it built up
// has to go when the run ends. Without this an "every:5m" automation leaked a
// full-context optimizer twelve times an hour, forever.
func TestRunReleasesTheThrowawaySession(t *testing.T) {
	eng := &fakeEngine{}
	s := New(nil, eng, func() (string, error) { return "auto-sess-2", nil })
	task, err := s.Create("nightly", "summarise", "every:1h")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	rec, err := s.RunNow(task.ID)
	if err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	if rec.Status != "ok" {
		t.Fatalf("run status = %q (%s), want ok", rec.Status, rec.Error)
	}
	if !eng.forgotSession("auto-sess-2") {
		t.Fatalf("engine state for the throwaway session was not released (forgot=%v)", eng.forgot)
	}
}

// The throwaway session has to be deleted too, not just forgotten in memory:
// each run otherwise appended one more identical row to the user's session list.
func TestRunDiscardsTheThrowawaySession(t *testing.T) {
	eng := &fakeEngine{}
	s := New(nil, eng, func() (string, error) { return "auto-sess-4", nil })
	var discarded []string
	s.SetSessionDiscard(func(id string) error {
		discarded = append(discarded, id)
		return nil
	})
	task, err := s.Create("nightly", "summarise", "every:1h")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	if _, err := s.RunNow(task.ID); err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	if len(discarded) != 1 || discarded[0] != "auto-sess-4" {
		t.Fatalf("discarded = %v, want [auto-sess-4]", discarded)
	}
}

// A stop request that lands while runDue is iterating must not launch the rest
// of the due list — each remaining task would cost a full run.
func TestRunDueLaunchesNothingAfterCancellation(t *testing.T) {
	eng := &fakeEngine{}
	s := New(nil, eng, func() (string, error) { return "auto-sess-3", nil })
	dueTask(t, s)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.runDue(ctx, time.Now())

	if n := eng.sendCount(); n != 0 {
		t.Fatalf("started %d run(s) after cancellation, want 0", n)
	}
}

// Stop is called from every shutdown path, including ones where the scheduler
// never started (list-only mode, in-memory fallback store).
func TestStopIsSafeBeforeStartAndRepeatable(t *testing.T) {
	s := New(nil, nil, nil)
	s.Stop()
	s.Stop()
}
