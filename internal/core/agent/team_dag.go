// Package agent — team plan DAG (M3): the leader's plan upgrades from a flat
// member→task list to a step DAG with explicit dependencies. The leader emits
// one step per line:
//
//	STEP: <id> | MEMBER: <name> | TASK: <instructions> | AFTER: <dep-ids or "-">
//
// The executor splits steps into topological layers: roots run in parallel,
// and a step runs only after everything in its AFTER finished — with the
// prerequisite outputs injected into its prompt. Layer parallelism is capped
// by maxTeamParallel (worktree/disk budget, design constraint: 并发 ≤3).
//
// Legacy plans (MEMBER: / "- " / "name:" formats) carry no STEP lines and
// keep the original flat-parallel path in team.go — zero regression risk.
package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// PlanStep is one parsed step of the leader's plan: a member's task plus its
// dependency on other steps.
type PlanStep struct {
	ID     string   // unique step id from the plan
	Member string   // executing member name
	Task   string   // the instruction text
	After  []string // step ids this step depends on (empty = root)
}

// maxTeamParallel caps how many team members run concurrently within one DAG
// layer. Every worktree-isolated member owns a checkout on disk; three is
// the design budget (docs/iBot设计_2026-12-03.md 约束 3).
const maxTeamParallel = 3

// parsePlanDAG extracts STEP lines from a leader plan into steps. Plans
// without STEP lines (legacy formats) return nil so the caller keeps the
// original parsePlan path.
func parsePlanDAG(plan string) []PlanStep {
	var steps []PlanStep
	for _, line := range strings.Split(plan, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "STEP:") {
			continue
		}
		if st, ok := parseStepLine(line); ok {
			steps = append(steps, st)
		}
	}
	return steps
}

// parseStepLine parses one `STEP: id | MEMBER: name | TASK: ... | AFTER: ...`
// line. Field order is not enforced (model output tolerance); a missing id,
// member, or task discards the line.
func parseStepLine(line string) (PlanStep, bool) {
	var st PlanStep
	for _, seg := range strings.Split(strings.TrimPrefix(line, "STEP:"), "|") {
		seg = strings.TrimSpace(seg)
		switch {
		case strings.HasPrefix(seg, "MEMBER:"):
			st.Member = strings.TrimSpace(seg[len("MEMBER:"):])
		case strings.HasPrefix(seg, "TASK:"):
			st.Task = strings.TrimSpace(seg[len("TASK:"):])
		case strings.HasPrefix(seg, "AFTER:"):
			after := strings.TrimSpace(seg[len("AFTER:"):])
			if after != "" && after != "-" {
				for _, d := range strings.Split(after, ",") {
					if d = strings.TrimSpace(d); d != "" {
						st.After = append(st.After, d)
					}
				}
			}
		default:
			// The first colon-free segment is the step id.
			if st.ID == "" && seg != "" && !strings.Contains(seg, ":") {
				st.ID = seg
			}
		}
	}
	if st.ID == "" || st.Member == "" || st.Task == "" {
		return PlanStep{}, false
	}
	return st, true
}

// dagLayers splits steps into topological layers: layer 0 holds the roots,
// every later layer's steps have all their dependencies in earlier layers.
// A dependency cycle is an error (the caller degrades to all-parallel).
// Dependencies pointing at unknown step ids are ignored so a hallucinated
// id cannot strand a real step forever.
func dagLayers(steps []PlanStep) ([][]PlanStep, error) {
	known := make(map[string]bool, len(steps))
	for _, s := range steps {
		known[s.ID] = true
	}
	pending := make([]PlanStep, len(steps))
	copy(pending, steps)
	for i := range pending {
		deps := pending[i].After[:0]
		for _, d := range pending[i].After {
			if known[d] {
				deps = append(deps, d)
			}
		}
		pending[i].After = deps
	}

	var layers [][]PlanStep
	placed := make(map[string]bool, len(steps))
	for len(pending) > 0 {
		var layer, rest []PlanStep
		for _, s := range pending {
			ready := true
			for _, d := range s.After {
				if !placed[d] {
					ready = false
					break
				}
			}
			if ready {
				layer = append(layer, s)
			} else {
				rest = append(rest, s)
			}
		}
		if len(layer) == 0 {
			return nil, fmt.Errorf("plan DAG has a dependency cycle among %d steps", len(rest))
		}
		for _, s := range layer {
			placed[s.ID] = true
		}
		layers = append(layers, layer)
		pending = rest
	}
	return layers, nil
}

// runPlanDAG executes the plan layer by layer: within a layer steps run in
// parallel (bounded by maxTeamParallel), and a step's prompt carries the
// outputs of the steps it depends on. A reviewer step without explicit
// dependencies receives the blackboard of everything completed so far
// (legacy reviewer semantics preserved in DAG form). Member outputs
// accumulate into result.MemberOutputs; errors never abort sibling steps.
func (tr *TeamRunner) runPlanDAG(
	ctx context.Context,
	def *TeamDef,
	steps []PlanStep,
	result *TeamResult,
	report func(format string, a ...any),
) {
	layers, err := dagLayers(steps)
	if err != nil {
		// A cycle is not fatal: drop the ordering and run everything in
		// parallel, with the failure recorded so the user sees it.
		result.Errors = append(result.Errors, err.Error()+"; running all steps in parallel without ordering")
		layers = [][]PlanStep{steps}
	}

	stepOutputs := make(map[string]string, len(steps))
	stepOwner := make(map[string]string, len(steps))
	sem := make(chan struct{}, maxTeamParallel)
	var mu sync.Mutex

	for li, layer := range layers {
		report("⛓ 计划第 %d/%d 层：%d 个步骤执行…\n", li+1, len(layers), len(layer))
		var wg sync.WaitGroup
		for _, step := range layer {
			member := findTeamMember(def.Members, step.Member)
			if member == nil {
				result.Errors = append(result.Errors, fmt.Sprintf("step %s: unknown member %q skipped", step.ID, step.Member))
				continue
			}
			wg.Add(1)
			go func(st PlanStep, m *TeamMember) {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						mu.Lock()
						result.Errors = append(result.Errors, fmt.Sprintf("%s (step %s): agent panic（已恢复）: %v", st.Member, st.ID, r))
						mu.Unlock()
					}
				}()
				sem <- struct{}{}
				defer func() { <-sem }()

				// Prompt = task + prerequisite outputs. A reviewer with no
				// explicit AFTER reviews the blackboard so far instead.
				mu.Lock()
				var prereqs []string
				if len(st.After) > 0 {
					for _, d := range st.After {
						if out, ok := stepOutputs[d]; ok {
							prereqs = append(prereqs, fmt.Sprintf("=== %s (%s) ===\n%s", d, stepOwner[d], out))
						}
					}
				} else if m.Role == RoleReviewer {
					for _, d := range orderedStepIDs(steps) {
						if out, ok := stepOutputs[d]; ok {
							prereqs = append(prereqs, fmt.Sprintf("=== %s (%s) ===\n%s", d, stepOwner[d], out))
						}
					}
				}
				mu.Unlock()

				prompt := st.Task
				if len(prereqs) > 0 {
					prompt = "Results from prerequisite steps:\n\n" + strings.Join(prereqs, "\n\n") +
						"\n\nYour task: " + st.Task
				}
				output, tokens, rerr := tr.runner.Run(ctx, &m.AgentDef, prompt)
				mu.Lock()
				result.TotalTokens += tokens
				if rerr != nil {
					result.Errors = append(result.Errors, fmt.Sprintf("%s (step %s): %v", st.Member, st.ID, rerr))
				} else {
					stepOutputs[st.ID] = output
					stepOwner[st.ID] = st.Member
					result.MemberOutputs[st.Member] = output
				}
				mu.Unlock()
			}(step, member)
		}
		wg.Wait()
	}
}

// orderedStepIDs returns the step ids in plan order — map iteration would
// shuffle the blackboard on every run.
func orderedStepIDs(steps []PlanStep) []string {
	ids := make([]string, 0, len(steps))
	for _, s := range steps {
		ids = append(ids, s.ID)
	}
	return ids
}
