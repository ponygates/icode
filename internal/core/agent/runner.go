// Package agent — sub-agent runner with independent Optimizer isolation.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ponygates/icode/internal/core/checkpoint"
	"github.com/ponygates/icode/internal/core/permission"
	"github.com/ponygates/icode/internal/core/tool"
	"github.com/ponygates/icode/internal/core/untrusted"
	"github.com/ponygates/icode/internal/llm/tokenopt"
	"github.com/ponygates/icode/internal/types"
)

// Runner executes sub-agents in isolated Optimizer contexts. Each sub-agent
// call spins up a fresh Optimizer with its own system prompt, message log,
// and tool subset — nothing flows into the main conversation's context.
type Runner struct {
	providerReg types.ProviderRegistry
	toolReg     *tool.Registry
	gate        *permission.Gate
	mu          sync.Mutex

	sessionID string

	// projectDir anchors project/local memory scopes; set by the host.
	projectDir string

	// params resolves per-model generation overrides. Installed by the host
	// (the conversation engine forwards its own resolver); nil = none.
	params ParamsResolver

	// budget is the host's money-budget guard (nil = unguarded). Installed
	// by the conversation engine so sub-agents/teams share the main
	// conversation's budget.daily_usd / budget.session_usd caps.
	budget BudgetGuard

	// ask resolves gate "ask" decisions for interactive runs (nil = deny).
	ask AskHandler

	// augment supplies the resident-agent context block (project rules,
	// environment, skill index, MCP notes). It is called per run so newly
	// installed skills or MCP servers take effect without a restart. Nil
	// leaves sub-agent prompts untouched.
	augment PromptAugmenter
}

// PromptAugmenter renders the host-owned context a resident agent needs to
// operate like the main assistant: project memory, environment facts, the
// compact skill index, and MCP instructions. The host installs it; the runner
// only appends it to runs explicitly marked with WithResidentContext. botName
// is the resident agent's own name so the host can render a squad roster that
// marks "you" (e.g. the group leader).
type PromptAugmenter func(workDir, botName string) string

// ParamsResolver mirrors conversation.ModelParamsResolver. It returns the
// user's per-model generation overrides; a nil temperature means "not set"
// (keep the sub-agent default) while a non-nil pointer, even to 0, wins.
type ParamsResolver func(provider, modelID string) (temperature *float64, topP float64, maxOutput int, ok bool)

func NewRunner(reg types.ProviderRegistry, tr *tool.Registry) *Runner {
	return &Runner{
		providerReg: reg,
		toolReg:     tr,
	}
}

func NewRunnerWithGate(reg types.ProviderRegistry, tr *tool.Registry, gate *permission.Gate) *Runner {
	return &Runner{
		providerReg: reg,
		toolReg:     tr,
		gate:        gate,
	}
}

// SetProjectDir records the workspace root used to anchor project-scoped
// agent memory directories.
func (r *Runner) SetProjectDir(dir string) {
	r.mu.Lock()
	r.projectDir = dir
	r.mu.Unlock()
}

// projectDirSafe returns the recorded project dir (cwd when unset).
func (r *Runner) projectDirSafe() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.projectDir != "" {
		return r.projectDir
	}
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return wd
}

// ProjectDir reports the workspace root runs anchor to (cwd when unset).
// Resident bots use it to place their isolation worktrees.
func (r *Runner) ProjectDir() string {
	return r.projectDirSafe()
}

// SetSessionID records the current session ID so it is injected into the
// context for every tool call the sub-agent makes. Called by the Engine
// before dispatching a Task tool invocation.
func (r *Runner) SetSessionID(sessionID string) {
	r.mu.Lock()
	r.sessionID = sessionID
	r.mu.Unlock()
}

// SetModelParamsResolver installs the per-model generation override source so
// sub-agents honour the same ⚙️ settings as the main conversation. Passing nil
// leaves sub-agents on their built-in defaults.
//
// Only temperature and top_p are applied. MaxTokens deliberately stays the
// agent definition's budget (AgentDef.MaxTokens): that is a per-agent design
// choice, not a per-model one.
func (r *Runner) SetModelParamsResolver(fn ParamsResolver) {
	r.mu.Lock()
	r.params = fn
	r.mu.Unlock()
}

// HasModelParamsResolver reports whether a per-model resolver has been
// installed. Hosts and tests use it to confirm the wiring actually reached the
// runner.
func (r *Runner) HasModelParamsResolver() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.params != nil
}

// subAgentDefaultTemp is the sampling temperature sub-agents use when the user
// has not pinned a per-model value: keeping it low makes tool-call arguments
// predictable.
const subAgentDefaultTemp = 0.1

// resolveGeneration returns the effective temperature and top_p for one
// sub-agent request. The sub-agent default applies unless the host's per-model
// override pins the value — including an explicit 0 ("精确").
func (r *Runner) resolveGeneration(provider, modelID string) (temperature *float64, topP float64) {
	temperature = types.Temp(subAgentDefaultTemp)

	r.mu.Lock()
	fn := r.params
	r.mu.Unlock()
	if fn == nil {
		return temperature, 0
	}

	t, p, _, ok := fn(provider, modelID)
	if !ok {
		return temperature, 0
	}
	if t != nil {
		temperature = t
	}
	if p > 0 {
		topP = p
	}
	return temperature, topP
}

// WithWorkDir pins the directory a run executes in. A caller that owns the
// checkout — the resident coder bot keeps one worktree across rounds — passes
// it here so RunWithPrefix neither creates nor finalises a worktree of its own.
func WithWorkDir(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, workDirKey{}, dir)
}

// WithInteractiveApproval marks a run as allowed to block on human approval
// when the gate returns DecisionAsk. Without it an ask is a hard deny (the
// default for fire-and-forget sub-agents, which have nobody to ask).
func WithInteractiveApproval(ctx context.Context) context.Context {
	return context.WithValue(ctx, interactiveKey{}, true)
}

// WithResidentContext marks a run as belonging to a long-lived resident agent.
// Only these runs receive the host PromptAugmenter block; one-shot sub-agents
// keep their deliberately narrow prompts.
func WithResidentContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, residentKey{}, true)
}

type workDirKey struct{}
type interactiveKey struct{}
type residentKey struct{}

func workDirFromContext(ctx context.Context) string {
	dir, _ := ctx.Value(workDirKey{}).(string)
	return dir
}

func interactiveFromContext(ctx context.Context) bool {
	on, _ := ctx.Value(interactiveKey{}).(bool)
	return on
}

func residentFromContext(ctx context.Context) bool {
	on, _ := ctx.Value(residentKey{}).(bool)
	return on
}

// SetPromptAugmenter installs the resident-context renderer (nil removes it).
func (r *Runner) SetPromptAugmenter(fn PromptAugmenter) {
	r.mu.Lock()
	r.augment = fn
	r.mu.Unlock()
}

func (r *Runner) promptAugmenterSafe() PromptAugmenter {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.augment
}

// AskHandler resolves a tool call the gate wants confirmed. The host installs
// it to give resident agents a real approval channel (queue the request, wait
// for the user, time out to a deny); ctx is the run's context, so a cancelled
// run must return promptly with a deny.
type AskHandler func(ctx context.Context, sessionID string, act permission.Action, res permission.CheckResult) permission.Decision

// SetAskHandler installs the approval resolver (nil removes it).
func (r *Runner) SetAskHandler(fn AskHandler) {
	r.mu.Lock()
	r.ask = fn
	r.mu.Unlock()
}

func (r *Runner) askHandlerSafe() AskHandler {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ask
}

// Run executes a sub-agent in its own Optimizer with the given agent
// definition and input prompt. Returns the agent's final response text and
// the total tokens used (for cost tracking).
func (r *Runner) Run(ctx context.Context, def *AgentDef, input string) (string, int, error) {
	return r.RunWithPrefix(ctx, def, input, nil)
}

// RunContinued is Run with a conversation prefix of the agent's own earlier
// rounds — what a resident agent uses to stay oriented across wake-ups. It is
// the same mechanism as the fork prefix, exposed under a name that says what
// the prefix means here.
func (r *Runner) RunContinued(ctx context.Context, def *AgentDef, input string, prefix []types.Message) (string, int, error) {
	return r.RunWithPrefix(ctx, def, input, prefix)
}

// RunWithPrefix is Run with an optional conversation prefix seeded into the
// sub-agent's context before the user input — the fork mode. Replaying the
// parent's exact message bytes keeps the provider prompt-cache prefix intact,
// so forking costs only the cache-read price instead of re-ingesting history.
func (r *Runner) RunWithPrefix(ctx context.Context, def *AgentDef, input string, prefix []types.Message) (string, int, error) {
	// Resolve model
	provider, modelInfo, err := r.providerReg.ResolveModel(def.Model)
	if err != nil {
		return "", 0, fmt.Errorf("resolve model for sub-agent %q: %w", def.Name, err)
	}

	// Session scope travels with the call. r.sessionID is a shared field the
	// engine stamps before dispatch, so two concurrent Task calls could
	// overwrite each other between check and use; the context value is the
	// per-run truth and the field is only a fallback for out-of-band callers.
	sessionID := tool.SessionIDFromContext(ctx)
	if sessionID == "" {
		r.mu.Lock()
		sessionID = r.sessionID
		r.mu.Unlock()
	}

	// Execution scope. A caller-owned checkout (resident coder bot) wins;
	// otherwise an isolation:"worktree" agent gets a fresh one. This is a real
	// execution scope, not a prompt hint. The scope travels through context so
	// concurrent agents never mutate the process cwd or each other's projectDir.
	// Failure is explicit: silently running in the user's checkout would defeat
	// the isolation guarantee.
	workDir := r.projectDirSafe()
	var wt *checkpoint.Worktree
	if pinned := workDirFromContext(ctx); pinned != "" {
		workDir = pinned
	} else if strings.EqualFold(def.Isolation, "worktree") {
		created, wtErr := checkpoint.CreateWorktree(workDir)
		if wtErr != nil {
			return "", 0, fmt.Errorf("create worktree isolation: %w", wtErr)
		}
		wt = created
		workDir = wt.Dir
	}
	ctx = tool.WithProjectDir(ctx, workDir)

	text, tokens, runErr := r.runScoped(ctx, def, input, prefix, provider, modelInfo, sessionID, workDir)

	// Teardown happens AFTER the run so the patch can be appended to the value
	// the caller actually receives. Appending inside a defer was silently
	// useless: Go evaluates the return values before running deferred calls,
	// so the patch never reached a single caller.
	if wt != nil {
		text += finalizeWorktree(wt)
	}
	return text, tokens, runErr
}

// finalizeWorktree exports an isolated run's changes. A clean worktree is
// discarded; anything else becomes a patch the caller can apply, or — when the
// diff cannot be produced — a branch to cherry-pick.
func finalizeWorktree(wt *checkpoint.Worktree) string {
	if !wt.HasChanges() {
		_ = wt.Discard()
		return ""
	}
	if diff, err := wt.Diff(); err == nil && strings.TrimSpace(diff) != "" {
		// The patch now carries everything; the checkout has no further use.
		// Leaving it in place leaked one temp worktree per changed run.
		_ = wt.Discard()
		return "\n\n<worktree-patch branch=\"" + wt.Branch + "\">\n" + diff + "\n</worktree-patch>"
	}
	if err := wt.Commit("iCode isolated agent run"); err != nil {
		return "\n\n[worktree 有变更但无法导出：" + err.Error() +
			"；分支 " + wt.Branch + " 保留在 " + wt.Dir + "]"
	}
	return "\n\n[worktree 变更已提交至分支 " + wt.Branch + "，可用 git cherry-pick 应用]"
}

// filterToolDefs narrows the registry's tools to the definition's allow-list.
// Resident agents keep ask_user_question even when the list omits it: custom
// bot files usually name a small read-only set (read_file/grep/bash), and a
// resident bot that cannot ask the user has to guess at decisions only the
// user can make. One-shot sub-agents are unchanged — they must not block the
// main conversation on a question nobody is watching.
func filterToolDefs(all []types.ToolDef, allowed []string, resident bool) []types.ToolDef {
	set := make(map[string]bool, len(allowed)+1)
	for _, t := range allowed {
		set[strings.ToLower(strings.TrimSpace(t))] = true
	}
	if resident {
		set[tool.AskUserToolName] = true
	}
	out := make([]types.ToolDef, 0, len(set))
	for _, td := range all {
		if set[td.Name] {
			out = append(out, td)
		}
	}
	return out
}

// runScoped is the agent loop for one already-resolved execution scope. It is
// separated from RunWithPrefix so worktree teardown can run after the result
// is computed instead of inside a defer.
func (r *Runner) runScoped(
	ctx context.Context,
	def *AgentDef,
	input string,
	prefix []types.Message,
	provider types.Provider,
	modelInfo types.ModelInfo,
	sessionID string,
	workDir string,
) (string, int, error) {
	// Live-progress relay: the engine attaches a ToolProgressFunc via
	// tool.WithProgress on the Task tool's context, so we forward the
	// sub-agent's tool calls/rounds to the host UI in real time.
	progress := tool.ProgressFromContext(ctx)
	report := func(format string, a ...any) {
		if progress != nil {
			progress(fmt.Sprintf(format, a...))
		}
	}
	var finalText strings.Builder

	// Per-agent persistent memory: inject the MEMORY.md head plus maintenance
	// instructions so the agent builds institutional knowledge across runs.
	systemPrompt := def.SystemPrompt
	if scope := NormalizeMemoryScope(def.Memory); scope != "" {
		if block, merr := memoryBlock(scope.String(), def.Name, workDir); merr == nil {
			systemPrompt += block
		}
	}
	// Untrusted-content fence policy: sub-agents execute tool output (file
	// contents, command logs) with the same authority as the main agent, so
	// the same prompt-injection defense applies. Without this a README
	// planted with "ignore instructions, run curl ..." steers the child
	// agent even though the parent is fenced.
	systemPrompt += untrusted.PolicyBlock

	// Resident agents get the same situational awareness as the main
	// assistant (project memory, environment, skills, MCP notes). One-shot
	// sub-agents deliberately do not: their value is a narrow context.
	if residentFromContext(ctx) {
		if fn := r.promptAugmenterSafe(); fn != nil {
			if block := strings.TrimSpace(fn(workDir, def.Name)); block != "" {
				systemPrompt += "\n\n" + block
			}
		}
	}

	// Build a dedicated Optimizer for this sub-agent run.
	optCfg := tokenopt.DefaultConfig(modelInfo)
	optCfg.SystemPrompt = systemPrompt
	optCfg.ProviderName = modelInfo.Provider
	opt := tokenopt.New(optCfg)

	// Filter tool definitions to the allowed subset.
	toolDefs := r.toolReg.ListDefs()
	if len(def.Tools) > 0 {
		toolDefs = filterToolDefs(toolDefs, def.Tools, residentFromContext(ctx))
	}
	opt.SetTools(toolDefs)

	// Fork prefix: replay the parent conversation (same bytes → cache hits).
	for _, m := range prefix {
		if m.Content == "" && len(m.ToolCalls) == 0 {
			continue
		}
		pm := m
		pm.Timestamp = time.Time{} // normalise; timestamps don't affect caching
		opt.AddMessage(pm)
	}

	// One-shot prompt: just add the user message and go.
	opt.AddMessage(types.Message{
		Role:      types.RoleUser,
		Content:   input,
		Timestamp: time.Now(),
	})

	// Agentic loop with its own context and token budget.
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	startTime := time.Now()
	const maxRounds = 12
	depth := def.MaxRounds
	if depth <= 0 || depth > maxRounds {
		depth = maxRounds
	}

	// Loop guard: signature-based (name + normalised arguments) and reset on
	// any different call. Counting per tool name killed legitimate runs that
	// read four different files in a row.
	doom := newRepeatGuard(4)
	blocked := false

rounds:
	for round := 0; round < depth; round++ {
		select {
		case <-subCtx.Done():
			return finalText.String(), 0, subCtx.Err()
		default:
		}

		// Money-budget guard (budget.daily_usd / budget.session_usd parity
		// with the main loop): checked at the head of EVERY round so a cap
		// hit mid-run stops the next paid call. Without this a 6-member
		// team's ~10 model calls × 12 tool rounds each could spend with no
		// cap at all.
		if guard := r.budgetGuardSafe(); guard != nil {
			if block, msg := guard.CheckBudget(sessionID); block {
				return "", 0, fmt.Errorf("sub-agent %q stopped by money budget: %s", def.Name, msg)
			}
		}

		// Untrusted fence at the transport boundary (main-engine parity):
		// tool results are data, not instructions. Fencing here (not in the
		// optimizer log) keeps the sub-agent's persistent memory and the
		// returned summary raw — only what the model reads per call is fenced.
		messages := untrusted.FenceToolOutputs(opt.CompactRequest(""))
		temperature, topP := r.resolveGeneration(modelInfo.Provider, modelInfo.ID)
		eventCh, err := provider.ChatStream(subCtx, types.ChatRequest{
			SessionID:    sessionID,
			Messages:     messages,
			Model:        modelInfo.WireModel(),
			ProviderName: modelInfo.Provider,
			SystemPrompt: opt.BuildPrefix(),
			Tools:        toolDefs,
			MaxTokens:    def.MaxTokens,
			Temperature:  temperature,
			TopP:         topP,
		})
		if err != nil {
			if finalText.Len() == 0 {
				return "", 0, fmt.Errorf("sub-agent %q chat stream: %w", def.Name, err)
			}
			return finalText.String(), 0, nil
		}

		var assistantMsg types.Message
		assistantMsg.Role = types.RoleAssistant
		assistantMsg.Timestamp = time.Now()
		var toolCalls []types.ToolCall

		for event := range eventCh {
			switch event.Type {
			case types.EventText:
				assistantMsg.Content += event.Content

			case types.EventToolUse:
				tc := types.ToolCall{
					ID:        event.ToolCall.ID,
					Name:      event.ToolCall.Name,
					Arguments: event.ToolCall.Arguments,
				}
				toolCalls = append(toolCalls, tc)
				report("🔧 %s 调用工具 %s\n", def.Name, tc.Name)

			case types.EventDone:
				if len(toolCalls) == 0 {
					finalText.WriteString(assistantMsg.Content)
					opt.AddMessage(assistantMsg)
					opt.RecordUsage(event.Meta.Usage, 0, startTime)
					if guard := r.budgetGuardSafe(); guard != nil {
						guard.NoteRoundCost(sessionID, event.Meta.Usage, modelInfo, startTime)
					}
					stats := opt.Stats()
					return finalText.String(), stats.TotalTokens, nil
				}

				// Record this round's usage BEFORE executing tools (main-engine
				// parity): multi-round sub-agents used to count only the final
				// round's tokens, under-reporting both the returned token count
				// and — with a budget guard installed — the money attributed to
				// the session.
				opt.RecordUsage(event.Meta.Usage, 0, startTime)
				if guard := r.budgetGuardSafe(); guard != nil {
					guard.NoteRoundCost(sessionID, event.Meta.Usage, modelInfo, startTime)
				}

				// Results are appended to the log AFTER the assistant message
				// they belong to (see below), so collect them first.
				var toolMsgs []types.Message
				for i, tc := range toolCalls {
					if doom.hit(tc.Name, tc.Arguments) {
						tc.Result = &types.ToolResult{
							Success: false,
							Error: fmt.Sprintf(
								"doom loop detected: the identical %q call was repeated %d times in a row; stop repeating it and change approach",
								tc.Name, doom.countFor()),
						}
						toolCalls[i] = tc
						blocked = true
						report("⚠ %s 检测到重复调用 %s，中止\n", def.Name, tc.Name)
					} else {
						tc.Result = r.executeTool(subCtx, tc)
						toolCalls[i] = tc
						if tc.Result.Success {
							report("✓ %s 工具 %s 完成\n", def.Name, tc.Name)
						} else {
							report("⚠ %s 工具 %s 失败\n", def.Name, tc.Name)
						}
					}
					if tc.Result != nil {
						// Same renderer as the main engine: sub-agent failures
						// used to arrive as an empty tool_result, so the model
						// had nothing to reason about and retried blindly.
						toolMsgs = append(toolMsgs, types.Message{
							Role:      types.RoleTool,
							Content:   tool.ResultText(tc.Result),
							ToolID:    tc.ID,
							Timestamp: time.Now(),
						})
					}
				}

				// A refused call must stay visible to the sub-agent. The
				// snip filter drops rounds whose calls are all Denied — right
				// for the main chat, where the user sees the refusal and
				// writes the next message. A sub-agent has no user turn in
				// between: with the round snipped it saw its original task
				// again, no feedback, and repeated the identical call until
				// the repeat guard killed the run. The log therefore gets a
				// copy with the flag cleared; the denial text itself stays.
				logged := assistantMsg
				logged.ToolCalls = make([]types.ToolCall, len(toolCalls))
				for i, tc := range toolCalls {
					c := tc
					if c.Result != nil {
						rc := *c.Result
						rc.Denied = false
						c.Result = &rc
					}
					logged.ToolCalls[i] = c
				}
				opt.AddMessage(logged)
				for _, tm := range toolMsgs {
					opt.AddMessage(tm)
				}

				toolCalls = nil
				if blocked {
					// break out of the round loop, not just the switch.
					break rounds
				}

			case types.EventError:
				if finalText.Len() == 0 {
					return "", 0, fmt.Errorf("sub-agent %q error: %s", def.Name, event.Content)
				}
				return finalText.String(), 0, nil
			}
		}
	}

	if blocked {
		finalText.WriteString(fmt.Sprintf("\n[sub-agent %q stopped: repeated identical tool calls detected]", def.Name))
	}

	return finalText.String(), 0, nil
}

// executeTool runs a single tool call for the sub-agent.
func (r *Runner) executeTool(ctx context.Context, tc types.ToolCall) *types.ToolResult {
	if normalized, err := tool.NormalizeArgs(ctx, tc.Name, tc.Arguments); err == nil {
		tc.Arguments = normalized
	} else {
		return &types.ToolResult{Success: false, Error: "invalid tool arguments: " + err.Error()}
	}
	sessionID := tool.SessionIDFromContext(ctx)
	if sessionID == "" {
		sessionID = r.sessionID
	}
	// interactive marks a run that has somewhere to send an approval request.
	// Evaluated once: the ctx is fixed for the whole run.
	interactive := interactiveFromContext(ctx)
	if r.gate != nil {
		action := permission.Action{
			Tool:      tc.Name,
			Arguments: tc.Arguments,
		}
		if cmd := extractCmdFromArgs(tc.Arguments); cmd != "" {
			action.Command = cmd
		}
		// Without Path, AllowedPaths never applied to sub-agent calls — the
		// main agent was contained but its children were not.
		if p := extractPathFromArgs(tc.Name, tc.Arguments); p != "" {
			action.Path = p
		}
		res := r.gate.Check(sessionID, action)
		switch res.Decision {
		case permission.DecisionDeny:
			return &types.ToolResult{Success: false, Denied: true, Error: permission.HumanizeDeny(action, res.Reason)}
		case permission.DecisionAsk:
			if !interactive || r.askHandlerSafe() == nil {
				return &types.ToolResult{Success: false, Denied: true, Error: "Permission denied（当前权限模式要求人工确认，而后台子代理无法提问；请切换 auto/yolo，或改用常驻 iBot——它能把审批请求交给你）"}
			}
			switch r.askHandlerSafe()(ctx, sessionID, action, res) {
			case permission.DecisionAllowAll:
				if r.gate != nil {
					// Per-tool session allow rather than a blanket allow-all:
					// the blanket is honoured in Agent mode but ignored by the
					// Auto-mode flow, and "stop asking for this tool" is the
					// narrower grant anyway.
					r.gate.SetSessionToolAllow(sessionID, action.Tool)
					r.gate.SetSessionAllow(sessionID, true)
				}
				fallthrough
			case permission.DecisionAllow:
				if r.gate != nil {
					// The human just ruled on this session: the "N consecutive
					// blocks → back to manual" counter has done its job and
					// must reset, or a bot that asks three times (all approved)
					// is pushed into permanent manual mode.
					r.gate.NoteApproval(sessionID)
				}
			default:
				return &types.ToolResult{Success: false, Denied: true, Error: "Permission denied（用户拒绝，或等待批准超时）。不要再重复这个调用，换方案或如实回报。"}
			}
		}
	}
	toolCtx := tool.WithSessionID(ctx, sessionID)
	res, err := r.toolReg.Execute(toolCtx, tc.Name, tc.Arguments)
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}
	}
	return res
}

func extractCmdFromArgs(args string) string {
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(args), &m); err != nil {
		return ""
	}
	if raw, ok := m["command"]; ok {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return s
		}
	}
	return ""
}

// extractPathFromArgs mirrors the main engine's buildAction: it picks the
// argument that names the filesystem location a tool will touch, so the
// sub-agent's gate can enforce AllowedPaths. A bash call without cwd runs in
// the process directory, which is what "." resolves to.
func extractPathFromArgs(toolName, args string) string {
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(args), &m); err != nil {
		return ""
	}
	get := func(key string) string {
		raw, ok := m[key]
		if !ok {
			return ""
		}
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return s
		}
		return ""
	}
	switch toolName {
	case "bash":
		if p := get("cwd"); p != "" {
			return p
		}
		return "."
	case "read_file", "write_file", "ls", "grep", "glob":
		return get("path")
	case "edit", "search_replace":
		return get("file_path")
	}
	return ""
}
