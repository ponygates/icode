// Package scheduler implements WorkBuddy-style scheduled automations: tasks
// that run a prompt through the conversation engine on a schedule (interval or
// daily-at-time), with persistent task definitions and a run history.
//
// Schedule formats (kept deliberately simple, no cron dependency):
//   - "every:30m"  — run every 30 minutes (supports s/m/h/d units)
//   - "every:6h"   — run every 6 hours
//   - "daily:09:00" — run once per day at 09:00 local time
//   - "idle"        — run during the configured off-peak window (智谱 Idle
//     Tasks parity): heavy/non-urgent work deferred to low-traffic hours.
package scheduler

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ponygates/icode/internal/llm/tokenopt"
	"github.com/ponygates/icode/internal/types"
)

// Task is a persisted automation definition.
type Task struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Prompt   string `json:"prompt"`
	Schedule string `json:"schedule"` // "every:30m" | "daily:09:00" | "idle"
	// Enabled is a pointer so an update patch that omits the field cannot be
	// mistaken for "disable the task" (the old bool always decoded to false).
	// nil means enabled.
	Enabled   *bool     `json:"enabled"`
	LastRun   time.Time `json:"last_run"`
	NextRun   time.Time `json:"next_run"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// enabled reports whether the task should fire. A nil pointer means enabled:
// freshly created tasks and rows written before the field became optional
// must keep running.
func (t Task) enabled() bool { return t.Enabled == nil || *t.Enabled }

func boolPtr(b bool) *bool { return &b }

// RunRecord is one execution result.
type RunRecord struct {
	ID         string    `json:"id"`
	TaskID     string    `json:"task_id"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Status     string    `json:"status"` // running | ok | error | interrupted
	Output     string    `json:"output"` // truncated (max 4000 chars)
	Error      string    `json:"error,omitempty"`
	// Tokens is the total token count consumed by this run (Claude Code
	// /usage Loops parity — per-loop totals make runaway /loop tasks visible).
	Tokens int `json:"tokens,omitempty"`
}

// Store is the persistence interface the scheduler needs. Implemented by the
// SQLite-backed db.Store (with its own tables) so the scheduler stays UI-free.
type Store interface {
	LoadAutomations() ([]Task, error)
	SaveAutomation(t Task) error
	DeleteAutomation(id string) error
	AppendAutomationRun(r RunRecord) error
	ListAutomationRuns(taskID string, limit int) ([]RunRecord, error)
}

// InterruptedRunStore is an optional persistence capability. A run left in the
// "running" state after a process restart is ambiguous: the model call may have
// completed externally. Recovery therefore records the interruption without
// replaying the prompt, which could duplicate side effects and spend.
type InterruptedRunStore interface {
	RecoverInterruptedRuns(staleBefore time.Time) (int, error)
}

// Engine is the subset of the conversation engine the scheduler needs.
type Engine interface {
	Send(ctx context.Context, sessionID, content string, attachments ...[]types.Attachment) (<-chan types.StreamEvent, error)
	// SessionStats reports per-session token usage; used to record how many
	// tokens each scheduled run consumed (nil when the session is unknown).
	SessionStats(sessionID string) *tokenopt.Stats
	// ForgetSession drops the engine's per-session state once a run is done.
	// Every run uses a throwaway session, so without this each fire of each
	// automation left a full-context optimizer resident until the process
	// exited.
	ForgetSession(sessionID string)
}

// SessionFactory creates a fresh session for a scheduled run and returns its
// ID. Implemented against types.SessionStore by the app layer.
type SessionFactory func() (string, error)

// Scheduler runs due automations in the background.
type Scheduler struct {
	mu      sync.Mutex
	tasks   map[string]*Task
	running map[string]bool // task IDs currently executing (ticker vs RunNow dedup)
	store   Store
	engine  Engine
	newSess SessionFactory
	cancel  context.CancelFunc

	// lifeCtx is the context in-flight runs derive from. Stop cancels it, so a
	// run that is mid-stream aborts instead of keeping the tick loop — and
	// therefore Stop — blocked for its whole 10-minute budget. Guarded by mu;
	// nil when the scheduler is not running.
	lifeCtx context.Context

	// loopDone is closed by the tick goroutine when it exits. Stop waits on it
	// with a deadline; a WaitGroup offers no way to give up waiting, and the
	// old blanket wg.Wait() is exactly what hung window close.
	loopDone chan struct{}

	// tickInterval overrides the ticker period (tests only; 0 = defaultTick).
	tickInterval time.Duration

	// discardSess deletes a run's throwaway session when the run ends (nil
	// keeps it). Set through SetSessionDiscard.
	discardSess func(sessionID string) error

	// idleStart / idleEnd define the off-peak window ("HH:MM", 24h) in which
	// "idle" tasks run. Default 00:00–06:00. idleStart > idleEnd wraps midnight.
	idleStart string
	idleEnd   string
}

const maxOutput = 4000

// defaultTick is how often due automations are checked.
const defaultTick = 20 * time.Second

// runBudget caps a single scheduled run.
const runBudget = 10 * time.Minute

// stopGrace bounds how long Stop waits for the tick loop to exit.
//
// Runs are cancelled through lifeCtx and normally unwind in milliseconds. The
// grace period exists so a provider call that ignores cancellation can never
// hang shutdown: the old code waited unconditionally, so stopping the
// scheduler while any automation was mid-run blocked for up to runBudget.
const stopGrace = 5 * time.Second

// drainGrace bounds the wait for the engine to close a capped stream, so the
// throwaway session can still be discarded after the output cap cancelled it.
const drainGrace = 200 * time.Millisecond

var durRe = regexp.MustCompile(`^every:(\d+)\s*([smhd])$`)
var dailyRe = regexp.MustCompile(`^daily:(\d{1,2}):(\d{2})$`)

// New creates a scheduler (not yet started). Load persisted tasks lazily.
// newSess creates the throwaway session each run executes in; pass nil to
// disable execution (list-only mode).
func New(store Store, engine Engine, newSess SessionFactory) *Scheduler {
	return &Scheduler{
		store: store, engine: engine, newSess: newSess,
		tasks: make(map[string]*Task), running: make(map[string]bool),
		idleStart: "00:00", idleEnd: "06:00",
	}
}

// SetIdleWindow configures the off-peak window for "idle" tasks ("HH:MM").
// idleStart > idleEnd expresses a window that wraps midnight.
func (s *Scheduler) SetIdleWindow(start, end string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if start != "" {
		s.idleStart = start
	}
	if end != "" {
		s.idleEnd = end
	}
}

// SetSessionDiscard registers a hook that deletes a run's throwaway session
// once the run is over. Without it every run leaves one more identical
// "定时任务" row in the session list, which is what the app layer observed:
// automations are pure background work and nobody ever opens those sessions.
func (s *Scheduler) SetSessionDiscard(fn func(sessionID string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discardSess = fn
}

// inIdleWindow reports whether now falls inside the off-peak window.
func inIdleWindow(now time.Time, start, end string) bool {
	if start == "" || end == "" {
		return false
	}
	cur := now.Format("15:04")
	if start <= end {
		return cur >= start && cur <= end
	}
	// Wraps midnight.
	return cur >= start || cur <= end
}

// nextIdleStart returns the next time the idle window begins (>= from).
func nextIdleStart(from time.Time, start string) time.Time {
	var hh, mm int
	if _, err := fmt.Sscanf(start, "%d:%d", &hh, &mm); err != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		hh, mm = 0, 0
	}
	next := time.Date(from.Year(), from.Month(), from.Day(), hh, mm, 0, 0, from.Location())
	if !next.After(from) {
		next = next.Add(24 * time.Hour)
	}
	return next
}

// Start begins the background tick loop. Loads persisted tasks first.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return // already running
	}
	inner, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	if s.store != nil {
		if ts, err := s.store.LoadAutomations(); err == nil {
			for i := range ts {
				s.tasks[ts[i].ID] = &ts[i]
			}
		} else {
			log.Printf("[scheduler] load automations: %v", err)
		}
		s.recoverInterrupted(inner, time.Now())
	}
	done := make(chan struct{})
	s.loopDone = done
	s.lifeCtx = inner
	interval := s.tickInterval
	if interval <= 0 {
		interval = defaultTick
	}
	go func() {
		defer close(done)
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-inner.Done():
				return
			case now := <-tick.C:
				s.runDue(inner, now)
			}
		}
	}()
}

// recoverInterrupted makes restart behaviour explicit and duplicate-safe.
// Persisted runs still marked "running" belong to a previous process; they are
// closed as "interrupted", never replayed. Missed periods are skipped rather
// than caught up in a burst, and each enabled task is scheduled from now.
// The caller holds s.mu during Start.
func (s *Scheduler) recoverInterrupted(ctx context.Context, now time.Time) {
	if recovery, ok := s.store.(InterruptedRunStore); ok {
		// Another process may legitimately be running against the shared
		// database. Only recover rows older than the maximum run duration plus
		// shutdown grace, so startup never marks an active peer interrupted.
		n, err := recovery.RecoverInterruptedRuns(now.Add(-runBudget - stopGrace))
		if err != nil {
			log.Printf("[scheduler] recover interrupted runs: %v", err)
		} else if n > 0 {
			log.Printf("[scheduler] marked %d interrupted run(s); no prompts were replayed", n)
		}
	}
	for _, t := range s.tasks {
		if !t.enabled() || t.NextRun.IsZero() || t.NextRun.After(now) || ctx.Err() != nil {
			continue
		}
		next, err := nextRunAfter(t.Schedule, now, s.idleStart)
		if err != nil {
			log.Printf("[scheduler] recover task %s: %v", t.ID, err)
			continue
		}
		t.NextRun = next
		t.UpdatedAt = now
		if s.store != nil {
			if err := s.store.SaveAutomation(*t); err != nil {
				log.Printf("[scheduler] persist recovered task %s: %v", t.ID, err)
			}
		}
	}
}

// Stop halts the tick loop. In-flight runs are cancelled, and the wait is
// bounded by stopGrace so shutdown cannot hang on a stuck provider call.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	cancel, done := s.cancel, s.loopDone
	s.cancel = nil
	s.loopDone = nil
	// lifeCtx is deliberately left in place: it is already cancelled, so a
	// RunNow that races with Stop derives from a dead context and fails fast
	// instead of running for the full budget against a half-shutdown process.
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(stopGrace):
		log.Printf("[scheduler] stop: tick loop still busy after %s; abandoning the in-flight run to process exit", stopGrace)
	}
}

// runContext is the base context for a run: the lifecycle context while the
// scheduler is running, Background for a RunNow issued before Start.
func (s *Scheduler) runContext() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lifeCtx != nil {
		return s.lifeCtx
	}
	return context.Background()
}

// runDue executes every enabled task whose NextRun has passed. "idle" tasks
// additionally require being inside the off-peak window; outside it they are
// re-queued to the next window start.
func (s *Scheduler) runDue(ctx context.Context, now time.Time) {
	s.mu.Lock()
	var due []*Task
	for _, t := range s.tasks {
		if !t.enabled() || t.NextRun.IsZero() || now.Before(t.NextRun) {
			continue
		}
		if t.Schedule == "idle" && !inIdleWindow(now, s.idleStart, s.idleEnd) {
			t.NextRun = nextIdleStart(now, s.idleStart)
			continue
		}
		due = append(due, t)
	}
	s.mu.Unlock()
	for _, t := range due {
		// Stopping must not launch the rest of the due list. Without this
		// check a stop request that lands mid-loop still paid a full run
		// (up to runBudget) for every remaining task.
		if ctx.Err() != nil {
			return
		}
		_, _ = s.runTask(t.ID)
	}
}

// List returns all tasks sorted by name.
func (s *Scheduler) List() []Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Task, 0, len(s.tasks))
	for _, t := range s.tasks {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get returns a task by ID (copy).
func (s *Scheduler) Get(id string) (Task, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return Task{}, false
	}
	return *t, true
}

// Create registers a new task. Returns the created task.
func (s *Scheduler) Create(name, prompt, schedule string) (Task, error) {
	if strings.TrimSpace(name) == "" {
		return Task{}, fmt.Errorf("name is required")
	}
	if strings.TrimSpace(prompt) == "" {
		return Task{}, fmt.Errorf("prompt is required")
	}
	next, err := nextRunAfter(schedule, time.Now(), s.idleStart)
	if err != nil {
		return Task{}, err
	}
	now := time.Now()
	t := Task{
		ID:        fmt.Sprintf("auto-%d", now.UnixNano()),
		Name:      strings.TrimSpace(name),
		Prompt:    strings.TrimSpace(prompt),
		Schedule:  strings.TrimSpace(schedule),
		Enabled:   boolPtr(true),
		NextRun:   next,
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.mu.Lock()
	s.tasks[t.ID] = &t
	s.mu.Unlock()
	if s.store != nil {
		if err := s.store.SaveAutomation(t); err != nil {
			log.Printf("[scheduler] persist create %s: %v", t.ID, err)
		}
	}
	return t, nil
}

// Update patches a task (name/prompt/schedule/enabled). Recomputes NextRun
// when the schedule or enabled state changed to true.
func (s *Scheduler) Update(id string, patch Task) (Task, error) {
	s.mu.Lock()
	t, ok := s.tasks[id]
	if !ok {
		s.mu.Unlock()
		return Task{}, fmt.Errorf("task %q not found", id)
	}
	origEnabled := t.enabled()
	if patch.Name != "" {
		t.Name = patch.Name
	}
	if patch.Prompt != "" {
		t.Prompt = patch.Prompt
	}
	if patch.Schedule != "" {
		if next, err := nextRunAfter(patch.Schedule, time.Now(), s.idleStart); err != nil {
			s.mu.Unlock()
			return Task{}, err
		} else {
			t.Schedule = patch.Schedule
			t.NextRun = next
		}
	}
	// Only an explicitly supplied enabled flag changes the state; an omitted
	// field leaves the task as it was.
	if patch.Enabled != nil {
		t.Enabled = boolPtr(*patch.Enabled)
		if *patch.Enabled && !origEnabled {
			if next, err := nextRunAfter(t.Schedule, time.Now(), s.idleStart); err == nil {
				t.NextRun = next
			}
		}
	}
	t.UpdatedAt = time.Now()
	out := *t
	s.mu.Unlock()
	if s.store != nil {
		if err := s.store.SaveAutomation(out); err != nil {
			log.Printf("[scheduler] persist update %s: %v", id, err)
		}
	}
	return out, nil
}

// Delete removes a task.
func (s *Scheduler) Delete(id string) error {
	s.mu.Lock()
	_, ok := s.tasks[id]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("task %q not found", id)
	}
	delete(s.tasks, id)
	s.mu.Unlock()
	if s.store != nil {
		return s.store.DeleteAutomation(id)
	}
	return nil
}

// RunNow executes a task immediately regardless of schedule. A second
// trigger (manual or ticker) while the task is still running is rejected
// rather than starting an overlapping run.
func (s *Scheduler) RunNow(id string) (RunRecord, error) {
	rec, started := s.runTask(id)
	if !started {
		return RunRecord{}, fmt.Errorf("%s", rec.Error)
	}
	return rec, nil
}

// History returns recent run records for a task.
func (s *Scheduler) History(taskID string, limit int) ([]RunRecord, error) {
	if s.store == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	return s.store.ListAutomationRuns(taskID, limit)
}

// runTask executes one task through the engine and records the result.
// The second result is false when the task could not start (unknown ID or a
// run already in flight), so callers can distinguish "rejected" from a
// completed run with an error status.
func (s *Scheduler) runTask(id string) (RunRecord, bool) {
	s.mu.Lock()
	t, ok := s.tasks[id]
	if !ok {
		s.mu.Unlock()
		return RunRecord{TaskID: id, Status: "error", Error: "task not found"}, false
	}
	if s.running[id] {
		s.mu.Unlock()
		return RunRecord{TaskID: id, Status: "error", Error: "task is already running"}, false
	}
	s.running[id] = true
	taskCopy := *t
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.running, id)
		s.mu.Unlock()
	}()
	rec := RunRecord{
		ID:        fmt.Sprintf("run-%d", time.Now().UnixNano()),
		TaskID:    id,
		StartedAt: time.Now(),
		Status:    "running",
	}
	s.persistRun(rec)

	// Run the prompt through the engine in a fresh session so automations
	// never touch the user's active chat history.
	sessID := ""
	if s.newSess != nil {
		if s2, err := s.newSess(); err == nil {
			sessID = s2
		}
	}
	stored := sessID != "" // only a persisted session may be discarded later
	if sessID == "" {
		sessID = fmt.Sprintf("auto-sess-%d", time.Now().UnixNano())
	}

	var out strings.Builder
	runErr := ""
	closed := false
	capped := false
	if s.engine != nil {
		// Derive from the scheduler's lifecycle context so Stop aborts the run
		// instead of waiting out the budget.
		ctx, cancel := context.WithTimeout(s.runContext(), runBudget)
		defer cancel()
		ch, err := s.engine.Send(ctx, sessID, taskCopy.Prompt)
		if err != nil {
			runErr = err.Error()
		} else {
		stream:
			for {
				select {
				case <-ctx.Done():
					// Run budget expired or the scheduler is shutting down.
					// Selecting on ctx is what makes cancellation effective
					// even when the provider never closes its channel.
					if runErr == "" {
						runErr = "run cancelled: " + ctx.Err().Error()
					}
					break stream
				case ev, ok := <-ch:
					if !ok {
						closed = true
						break stream
					}
					switch ev.Type {
					case types.EventText:
						out.WriteString(ev.Content)
						if out.Len() > maxOutput*2 {
							// Enough output to fill the record; the rest of
							// the stream is not worth the tokens.
							capped = true
							cancel()
							break stream
						}
					case types.EventError:
						if ev.Content != "" {
							runErr = ev.Content
						}
					}
				}
			}
			// After the output cap we stop reading, but the engine still has to
			// persist the partial turn and close the stream. Wait for that
			// close briefly so the session can be discarded below — otherwise
			// every long run left a session row behind. A shutdown cancel is
			// not waited on: that path is already unwinding on its own.
			if capped && stored && s.discardSess != nil {
				deadline := time.After(drainGrace)
			drain:
				for {
					select {
					case _, open := <-ch:
						if !open {
							closed = true
							break drain
						}
					case <-deadline:
						break drain
					}
				}
			}
		}
	} else {
		runErr = "engine unavailable"
	}

	text := out.String()
	if len(text) > maxOutput {
		text = text[:maxOutput] + "\n…(截断)"
	}
	rec.Output = text
	rec.Error = runErr
	rec.FinishedAt = time.Now()
	// Record this run's token usage so /usage can break loops down by cost
	// (Claude Code /usage Loops parity).
	if s.engine != nil {
		if st := s.engine.SessionStats(sessID); st != nil {
			rec.Tokens = st.TotalTokens
		}
		// The run is over and the session is throwaway, so release the engine
		// state it accumulated. Must come after SessionStats — that reads the
		// same optimizer.
		s.engine.ForgetSession(sessID)
	}
	// Discard the throwaway session itself. Nothing reads these — the run record
	// already holds the output — and leaving them behind added one more
	// identical row to the user's session list on every single fire.
	if closed && stored && s.discardSess != nil {
		if err := s.discardSess(sessID); err != nil {
			log.Printf("[scheduler] discard run session %s: %v", sessID, err)
		}
	}
	if runErr != "" {
		rec.Status = "error"
	} else {
		rec.Status = "ok"
	}

	// Update task LastRun + recompute NextRun. The next run is counted from
	// completion, not start: a task that outlives its own interval must not
	// fire again immediately on the next tick.
	s.mu.Lock()
	if cur, ok := s.tasks[id]; ok {
		cur.LastRun = rec.StartedAt
		if cur.enabled() {
			if next, err := nextRunAfter(cur.Schedule, time.Now(), s.idleStart); err == nil {
				cur.NextRun = next
			}
		}
		cur.UpdatedAt = time.Now()
		if s.store != nil {
			_ = s.store.SaveAutomation(*cur)
		}
	}
	s.mu.Unlock()

	s.persistRun(rec)
	log.Printf("[scheduler] task %s (%s) → %s in %s", id, taskCopy.Name, rec.Status, time.Since(rec.StartedAt).Round(time.Millisecond))
	return rec, true
}

// LoopStat is the aggregated cost of one scheduled loop task — the shape
// /usage renders as its "Loops 分解" section (Claude Code parity).
type LoopStat struct {
	TaskID   string    `json:"task_id"`
	Name     string    `json:"name"`
	Schedule string    `json:"schedule"`
	Runs     int       `json:"runs"`
	Tokens   int       `json:"tokens"`
	LastRun  time.Time `json:"last_run"`
	Enabled  bool      `json:"enabled"`
	Errors   int       `json:"errors"`
}

// TokensPerRun reports average tokens per run (0 when there are no runs).
func (l LoopStat) TokensPerRun() int {
	if l.Runs == 0 {
		return 0
	}
	return l.Tokens / l.Runs
}

// LoopStats aggregates run history per task so runaway /loop jobs are easy to
// spot (Claude Code /usage Loops parity: run count, total tokens, tokens per
// run, last run).
func (s *Scheduler) LoopStats() []LoopStat {
	s.mu.Lock()
	tasks := make([]Task, 0, len(s.tasks))
	for _, t := range s.tasks {
		tasks = append(tasks, *t)
	}
	s.mu.Unlock()

	out := make([]LoopStat, 0, len(tasks))
	for _, t := range tasks {
		st := LoopStat{
			TaskID:   t.ID,
			Name:     t.Name,
			Schedule: t.Schedule,
			LastRun:  t.LastRun,
			Enabled:  t.enabled(),
		}
		if s.store != nil {
			if runs, err := s.store.ListAutomationRuns(t.ID, 0); err == nil {
				for _, r := range runs {
					st.Runs++
					st.Tokens += r.Tokens
					if r.Status == "error" {
						st.Errors++
					}
					if r.FinishedAt.After(st.LastRun) {
						st.LastRun = r.FinishedAt
					}
				}
			}
		}
		out = append(out, st)
	}
	// Heaviest loops first.
	sort.SliceStable(out, func(i, j int) bool { return out[i].Tokens > out[j].Tokens })
	return out
}

func (s *Scheduler) persistRun(r RunRecord) {
	if s.store == nil {
		return
	}
	if err := s.store.AppendAutomationRun(r); err != nil {
		log.Printf("[scheduler] persist run: %v", err)
	}
}

// NextRunAfter computes the next fire time for a schedule string using the
// default idle window. Exported for the resident iBot manager (agent
// package), which reuses the same schedule formats — "every:30m",
// "daily:09:00", "cron:0 9 * * 1-5" — without a cron dependency.
func NextRunAfter(schedule string, from time.Time) (time.Time, error) {
	return nextRunAfter(schedule, from, "00:00")
}

// NextRunAfterIn is NextRunAfter with an explicit location: cron 与 daily
// 说的是"墙上时间"，必须能在指定时区里求值（"每天 9 点"在东京和在上海
// 不是同一个时刻）。every:/rrule:/idle 是相对或窗口语义，时区不影响结果。
func NextRunAfterIn(schedule string, from time.Time, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.Local
	}
	return nextRunAfter(schedule, from.In(loc), "00:00")
}

// nextRunAfter computes the next fire time from a schedule string. idleStart
// is the off-peak window start ("HH:MM") used for "idle" schedules.
func nextRunAfter(schedule string, from time.Time, idleStart string) (time.Time, error) {
	sched := strings.TrimSpace(strings.ToLower(schedule))
	if sched == "idle" {
		return nextIdleStart(from, idleStart), nil
	}
	if strings.HasPrefix(sched, "cron:") {
		return NextCronAfter(strings.TrimSpace(sched[len("cron:"):]), from, from.Location())
	}
	if strings.HasPrefix(sched, "rrule:") {
		r, err := parseRRule(strings.TrimSpace(sched[len("rrule:"):]))
		if err != nil {
			return time.Time{}, err
		}
		return r.next(from), nil
	}
	if m := durRe.FindStringSubmatch(sched); m != nil {
		var unit time.Duration
		switch m[2] {
		case "s":
			unit = time.Second
		case "m":
			unit = time.Minute
		case "h":
			unit = time.Hour
		case "d":
			unit = 24 * time.Hour
		}
		var n int
		fmt.Sscanf(m[1], "%d", &n)
		return from.Add(time.Duration(n) * unit), nil
	}
	if m := dailyRe.FindStringSubmatch(sched); m != nil {
		var hh, mm int
		fmt.Sscanf(m[1], "%d", &hh)
		fmt.Sscanf(m[2], "%d", &mm)
		if hh < 0 || hh > 23 || mm < 0 || mm > 59 {
			return time.Time{}, fmt.Errorf("invalid daily time %q (use daily:HH:MM)", schedule)
		}
		next := time.Date(from.Year(), from.Month(), from.Day(), hh, mm, 0, 0, from.Location())
		if !next.After(from) {
			next = next.Add(24 * time.Hour)
		}
		return next, nil
	}
	return time.Time{}, fmt.Errorf("invalid schedule %q (use \"every:30m\", \"daily:09:00\", \"cron:0 9 * * 1-5\" or \"idle\")", schedule)
}

// DescribeSchedule returns a human-readable rendering of a schedule string.
func DescribeSchedule(schedule string) string {
	sched := strings.ToLower(strings.TrimSpace(schedule))
	if sched == "idle" {
		return "闲时（低峰窗口）"
	}
	if strings.HasPrefix(sched, "rrule:") {
		if r, err := parseRRule(strings.TrimSpace(sched[len("rrule:"):])); err == nil {
			return describeRRule(r)
		}
		return schedule
	}
	if strings.HasPrefix(sched, "cron:") {
		return DescribeCron(strings.TrimSpace(sched[len("cron:"):]))
	}
	if m := durRe.FindStringSubmatch(sched); m != nil {
		return "每 " + m[1] + " " + map[string]string{"s": "秒", "m": "分钟", "h": "小时", "d": "天"}[m[2]]
	}
	if m := dailyRe.FindStringSubmatch(sched); m != nil {
		return "每天 " + m[1] + ":" + m[2]
	}
	return schedule
}
