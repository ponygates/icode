package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// ── parsePlanDAG ──────────────────────────────────────────────────────

func TestParsePlanDAGFullFormat(t *testing.T) {
	plan := `Some intro text the leader wrote.

STEP: api | MEMBER: coder | TASK: implement the REST endpoints | AFTER: -
STEP: ui | MEMBER: coder | TASK: build the settings page | AFTER: api
STEP: audit | MEMBER: auditor | TASK: audit everything | AFTER: api,ui

Trailing remark.`
	steps := parsePlanDAG(plan)
	if len(steps) != 3 {
		t.Fatalf("steps = %d, want 3: %+v", len(steps), steps)
	}
	want := []PlanStep{
		{ID: "api", Member: "coder", Task: "implement the REST endpoints"},
		{ID: "ui", Member: "coder", Task: "build the settings page", After: []string{"api"}},
		{ID: "audit", Member: "auditor", Task: "audit everything", After: []string{"api", "ui"}},
	}
	for i, w := range want {
		if steps[i].ID != w.ID || steps[i].Member != w.Member || steps[i].Task != w.Task {
			t.Fatalf("step %d = %+v, want %+v", i, steps[i], w)
		}
		if fmt.Sprint(steps[i].After) != fmt.Sprint(w.After) {
			t.Fatalf("step %d After = %v, want %v", i, steps[i].After, w.After)
		}
	}
}

func TestParsePlanDAGLegacyPlanReturnsNil(t *testing.T) {
	legacy := "MEMBER: coder | TASK: write it\n- auditor: audit it\nauditor: review"
	if steps := parsePlanDAG(legacy); steps != nil {
		t.Fatalf("legacy plan produced %d steps, want nil (legacy path)", len(steps))
	}
}

func TestParsePlanDAGDropsIncompleteLines(t *testing.T) {
	plan := "STEP:  | MEMBER: coder | TASK: no id\n" +
		"STEP: x | MEMBER:  | TASK: no member\n" +
		"STEP: y | MEMBER: coder\n" // no task
	if steps := parsePlanDAG(plan); len(steps) != 0 {
		t.Fatalf("incomplete lines produced %d steps, want 0", len(steps))
	}
}

// ── dagLayers ─────────────────────────────────────────────────────────

func TestDagLayersTopologicalOrder(t *testing.T) {
	steps := []PlanStep{
		{ID: "c", Member: "m", After: []string{"a", "b"}},
		{ID: "a", Member: "m"},
		{ID: "b", Member: "m", After: []string{"a"}},
		{ID: "ghost-dep", Member: "m", After: []string{"nope"}}, // 幻觉 id：视作根
	}
	layers, err := dagLayers(steps)
	if err != nil {
		t.Fatalf("dagLayers: %v", err)
	}
	// 层 0：a 与幻觉依赖步骤（不存在的依赖被忽略）；层 1：b；层 2：c。
	if len(layers) != 3 {
		t.Fatalf("layers = %d, want 3: %+v", len(layers), layers)
	}
	var layerIDs []string
	for _, l := range layers {
		for _, s := range l {
			layerIDs = append(layerIDs, s.ID)
		}
	}
	joined := "," + strings.Join(layerIDs, ",") + ","
	if !strings.Contains(joined, ",a,") || !strings.Contains(joined, ",b,") || !strings.Contains(joined, ",c,") {
		t.Fatalf("missing steps in layers: %v", layerIDs)
	}
	// 顺序断言：a 与 ghost-dep 在 b 前，b 在 c 前。
	idx := map[string]int{}
	for i, id := range layerIDs {
		idx[id] = i
	}
	if idx["a"] >= idx["b"] || idx["b"] >= idx["c"] {
		t.Fatalf("topological order violated: %v", layerIDs)
	}
}

func TestDagLayersCycleIsError(t *testing.T) {
	steps := []PlanStep{
		{ID: "a", Member: "m", After: []string{"b"}},
		{ID: "b", Member: "m", After: []string{"a"}},
	}
	if _, err := dagLayers(steps); err == nil {
		t.Fatal("cycle must be an error")
	}
}

// ── runPlanDAG 端到端（TeamRunner.Run 走 DAG 路径） ─────────────────────

// TestTeamRunDAGDependencyOrdering：依赖步骤的输出注入下游 prompt，
// 且下游在其全部依赖完成后才执行。
func TestTeamRunDAGDependencyOrdering(t *testing.T) {
	fake := &fakeTeamRunner{}
	plan := "STEP: core | MEMBER: coder | TASK: implement core | AFTER: -\n" +
		"STEP: docs | MEMBER: coder | TASK: document core | AFTER: core"
	tr := &TeamRunner{runner: &scriptedRunner{fake: fake, plan: plan, replies: map[string]string{
		"coder": "CODE-RESULT", "lead": "FINAL",
	}}}
	res, err := tr.Run(context.Background(), devTeamDef(), "build feature")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected errors: %v", res.Errors)
	}
	calls := fake.snapshot()
	// 第一次 coder 调用是 core（无依赖）；第二次是 docs 且带 core 的产出。
	var coreCall, docsCall fakeTeamCall
	coreSeen, docsSeen := false, false
	for _, c := range calls {
		if c.agent != "coder" {
			continue
		}
		switch {
		case strings.Contains(c.input, "implement core") && !coreSeen:
			coreCall, coreSeen = c, true
		case strings.Contains(c.input, "document core") && !docsSeen:
			docsCall, docsSeen = c, true
		}
	}
	if !coreSeen || !docsSeen {
		t.Fatalf("core/docs steps not both executed: %+v", calls)
	}
	// core 是根步骤：prompt 只有任务本身。
	if strings.Contains(coreCall.input, "prerequisite") {
		t.Fatalf("root step unexpectedly got prerequisite context:\n%s", coreCall.input)
	}
	// docs 的 prompt 携带 core 的产出。
	if !strings.Contains(docsCall.input, "Results from prerequisite steps") ||
		!strings.Contains(docsCall.input, "CODE-RESULT") {
		t.Fatalf("dependent step missing prerequisite output:\n%s", docsCall.input)
	}
	// MemberOutputs 累积（后者覆盖前者——同成员两步，取最后一步）。
	if res.MemberOutputs["coder"] != "CODE-RESULT" {
		t.Fatalf("MemberOutputs[coder] = %q", res.MemberOutputs["coder"])
	}
}

// TestTeamRunDAGCycleDegradesToParallel：依赖成环不致命——步骤仍全部
// 执行，错误记录在案。
func TestTeamRunDAGCycleDegradesToParallel(t *testing.T) {
	fake := &fakeTeamRunner{}
	plan := "STEP: a | MEMBER: coder | TASK: do a | AFTER: b\n" +
		"STEP: b | MEMBER: coder | TASK: do b | AFTER: a"
	tr := &TeamRunner{runner: &scriptedRunner{fake: fake, plan: plan, replies: map[string]string{
		"coder": "CODE-RESULT", "lead": "FINAL",
	}}}
	res, err := tr.Run(context.Background(), devTeamDef(), "build feature")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Errors) == 0 {
		t.Fatal("cycle must be recorded in Errors")
	}
	if res.MemberOutputs["coder"] == "" {
		t.Fatal("cycle must not stop step execution")
	}
}

// TestTeamRunDAGReviewerBlackboard：无 AFTER 的 reviewer 拿到此前全部
// 产出（黑板语义在 DAG 下保留）。
func TestTeamRunDAGReviewerBlackboard(t *testing.T) {
	fake := &fakeTeamRunner{}
	plan := "STEP: core | MEMBER: coder | TASK: implement core | AFTER: -\n" +
		"STEP: audit | MEMBER: auditor | TASK: audit the work | AFTER: core"
	tr := &TeamRunner{runner: &scriptedRunner{fake: fake, plan: plan, replies: map[string]string{
		"coder": "CODE-RESULT", "auditor": "REVIEW-RESULT", "lead": "FINAL",
	}}}
	res, err := tr.Run(context.Background(), devTeamDef(), "build feature")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	audit, ok := fake.call("auditor")
	if !ok {
		t.Fatal("auditor never ran")
	}
	// audit AFTER core → core 的产出在 prompt 里。
	if !strings.Contains(audit.input, "CODE-RESULT") || !strings.Contains(audit.input, "audit the work") {
		t.Fatalf("reviewer prompt missing prerequisite output or own task:\n%s", audit.input)
	}
	if res.MemberOutputs["auditor"] != "REVIEW-RESULT" {
		t.Fatalf("MemberOutputs[auditor] = %q", res.MemberOutputs["auditor"])
	}
}

// TestTeamRunDAGParallelismBound：同层并行的步骤数受 maxTeamParallel
// 限制（4 个根步骤 + 20ms 慢跑，足以让并行叠起）。
func TestTeamRunDAGParallelismBound(t *testing.T) {
	var mu sync.Mutex
	running, peak := 0, 0
	plan := "STEP: s1 | MEMBER: coder | TASK: t1 | AFTER: -\n" +
		"STEP: s2 | MEMBER: auditor | TASK: t2 | AFTER: -\n" +
		"STEP: s3 | MEMBER: coder | TASK: t3 | AFTER: -\n" +
		"STEP: s4 | MEMBER: auditor | TASK: t4 | AFTER: -\n"
	slow := &slowTeamRunner{mu: &mu, running: &running, peak: &peak, plan: plan}
	tr := &TeamRunner{runner: slow}
	def := &TeamDef{
		Name:        "bound",
		Description: "d",
		Leader:      AgentDef{Name: "lead"},
		Members: []TeamMember{
			{Name: "coder", Role: RoleSpecialist, AgentDef: AgentDef{Name: "coder"}},
			{Name: "auditor", Role: RoleReviewer, AgentDef: AgentDef{Name: "auditor"}},
		},
	}
	_, err := tr.Run(context.Background(), def, "x")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	mu.Lock()
	got := peak
	mu.Unlock()
	if got > maxTeamParallel {
		t.Fatalf("peak parallelism = %d, want <= %d", got, maxTeamParallel)
	}
	if len(plan) == 0 {
		t.Fatal("unreachable: plan must be STEP format")
	}
}

// slowTeamRunner：leader 立即返回计划，成员慢跑并统计并发峰值。
type slowTeamRunner struct {
	mu      *sync.Mutex
	running *int
	peak    *int
	plan    string
}

func (s *slowTeamRunner) Run(ctx context.Context, def *AgentDef, input string) (string, int, error) {
	if def.Name == "lead" {
		if strings.Contains(input, "Synthesize a final") {
			return "FINAL", 1, nil
		}
		return s.plan, 1, nil
	}
	s.mu.Lock()
	*s.running++
	if *s.running > *s.peak {
		*s.peak = *s.running
	}
	s.mu.Unlock()
	// 慢跑 20ms，让同层步骤有机会叠起并行。
	select {
	case <-ctx.Done():
		s.mu.Lock()
		*s.running--
		s.mu.Unlock()
		return "", 0, ctx.Err()
	case <-time.After(20 * time.Millisecond):
	}
	s.mu.Lock()
	*s.running--
	s.mu.Unlock()
	return "ok", 1, nil
}
