// Package tokenopt implements the Cache-First Loop — iCode's core token-saving mechanism.
//
// Design (inspired by Reasonix + extended for multi-provider support):
//
//  1. Immutable Prefix — system prompt + tool definitions placed at position 0,
//     kept stable across turns so providers can reuse KV cache entries.
//
//  2. Append-Only Log — conversation messages accumulate in strict order;
//     no edits or deletions that would invalidate cached prefixes.
//
//  3. Volatile Scratch — tool call results for the current turn are ephemeral;
//     they are appended after the stable prefix and discarded after the turn.
//
//  4. Smart Compaction — when context exceeds the model's window, older messages
//     are summarized and folded into the system prefix, preserving cache stability.
//
//  5. Provider Strategies — per-provider cache hint placement and compaction policies.
package tokenopt

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ponygates/icode/internal/types"
)

// CompactionStrategy defines how context overflow is handled.
type CompactionStrategy string

const (
	// StrategySummarize compresses old messages into a summary injected into the prefix.
	StrategySummarize CompactionStrategy = "summarize"

	// StrategyDrop drops the oldest messages, keeping recent context.
	StrategyDrop CompactionStrategy = "drop"

	// StrategyNone disables compaction (will hit context limit errors).
	StrategyNone CompactionStrategy = "none"
)

// CacheStrategy defines per-provider cache hint behavior.
type CacheStrategy struct {
	// MarkSystem marks the system prompt for caching.
	MarkSystem bool

	// MarkTools marks the last tool definition for caching (Anthropic style).
	MarkTools bool

	// StablePrefix indicates the provider has a stable prefix-cache (DeepSeek).
	StablePrefix bool

	// MaxCacheTokens is the maximum number of tokens that can be cached.
	MaxCacheTokens int
}

// ProviderCacheStrategies maps provider names to their cache strategies.
var ProviderCacheStrategies = map[string]CacheStrategy{
	"deepseek": {
		MarkSystem:     true,
		StablePrefix:   true,
		MaxCacheTokens: 65536,
	},
	"anthropic": {
		MarkSystem:     true,
		MarkTools:      true,
		MaxCacheTokens: 131072,
	},
	"openrouter": {
		MarkSystem: true,
	},
}

// Stats tracks token usage over a session.
type Stats struct {
	PromptTokens       int         `json:"prompt_tokens"`
	CompletionTokens   int         `json:"completion_tokens"`
	TotalTokens        int         `json:"total_tokens"`
	CacheHitTokens     int         `json:"cache_hit_tokens"`
	CacheWriteTokens   int         `json:"cache_write_tokens"`
	CacheHitRate       float64     `json:"cache_hit_rate"`
	EstimatedCost      float64     `json:"estimated_cost"`
	EstimatedSavedCost float64     `json:"estimated_saved_cost"`
	CompactionsDone    int         `json:"compactions_done"`
	TokensSaved        int         `json:"tokens_saved"`
	AttachmentsEvicted int         `json:"attachments_evicted,omitempty"`
	Rounds             []RoundStat `json:"rounds,omitempty"`
}

type RoundStat struct {
	Turn       int           `json:"turn"`
	Prompt     int           `json:"prompt"`
	Completion int           `json:"completion"`
	CacheHit   int           `json:"cache_hit"`
	Cost       float64       `json:"cost"`
	Duration   time.Duration `json:"duration"`
}

// CompactionRecord tracks what was compacted.
type CompactionRecord struct {
	OriginalMsgCount int    `json:"original_msg_count"`
	KeptMsgCount     int    `json:"kept_msg_count"`
	OriginalTokens   int    `json:"original_tokens"`
	CompressedTokens int    `json:"compressed_tokens"`
	Summary          string `json:"summary,omitempty"`
}

// Optimizer is the central token optimization engine.
type Optimizer struct {
	mu sync.Mutex

	systemPrompt string
	providerName string
	toolSchemas  []types.ToolDef
	messageLog   []types.Message
	modelInfo    types.ModelInfo

	compactThreshold float64
	strategy         CompactionStrategy

	// maxCompactTokens caps the effective compaction threshold so that
	// models with very large context windows (e.g. 1M tokens) still trigger
	// compaction at a practical size instead of only when ~80% of the window
	// is full. 0 means "no ceiling" (fall back to window fraction only).
	maxCompactTokens int

	// The last compaction summary — injected into prefix for cache stability.
	compactionSummary string

	// Running statistics.
	stats Stats

	// Cache strategy for this provider.
	cacheStrategy CacheStrategy

	// turnStartIdx tracks the index in messageLog where the current user
	// turn began. When a new user message arrives, tool results from the
	// previous turn (between turnStartIdx and len(messageLog)) are folded
	// into short placeholders to keep the context lean.
	turnStartIdx int

	// Snip filter — zero-cost removal of useless turns before any
	// higher-level compression is applied. Part of the 5-layer pipeline.
	snipFilter *SnipFilter
	snipConfig SnipConfig

	// Attachment eviction — keeps only the most recent N multimodal
	// attachments in context; older base64 payloads are replaced with
	// short placeholders (v0.23 token-saving layer).
	attachCfg AttachmentEvictionConfig
}

// Config tunes the optimizer behavior.
type Config struct {
	ModelInfo    types.ModelInfo
	SystemPrompt string
	ProviderName string
	Strategy     CompactionStrategy

	// CompactThreshold is the fraction of context window that triggers compaction.
	CompactThreshold float64

	// MaxCompactTokens, when non-zero, caps the effective compaction
	// threshold. This prevents huge-window models from growing forever and
	// forces compaction at a practical size (e.g. 128k tokens).
	MaxCompactTokens int

	// MinKeepMessages is the minimum number of recent messages to always keep.
	MinKeepMessages int

	// Snip controls zero-cost filtering of useless turns.
	// Zero value = use defaults (default snip config).
	Snip SnipConfig

	// PresetSummary seeds compactionSummary with an archived session summary
	// (from sessionum) on first construction, so a resumed session's earlier
	// work is injected into the system prefix before any automatic compaction
	// happens.
	PresetSummary string

	// Attachment controls multimodal attachment eviction.
	// Zero value = use defaults (keep the most recent 2 attachments).
	Attachment AttachmentEvictionConfig
}

// DefaultConfig returns sensible defaults.
func DefaultConfig(model types.ModelInfo) Config {
	return Config{
		ModelInfo:        model,
		CompactThreshold: 0.80,
		MinKeepMessages:  4,
		MaxCompactTokens: 128000,
		Strategy:         StrategySummarize,
	}
}

// MaxCompactTokensDefault is the ceiling applied when a model's window-based
// threshold would exceed it.
const MaxCompactTokensDefault = 128000

// New creates an optimizer for a given model.
func New(cfg Config) *Optimizer {
	if cfg.CompactThreshold <= 0 {
		cfg.CompactThreshold = 0.80
	}
	if cfg.MinKeepMessages <= 0 {
		cfg.MinKeepMessages = 4
	}
	if cfg.MaxCompactTokens <= 0 && cfg.Strategy != StrategyNone {
		cfg.MaxCompactTokens = MaxCompactTokensDefault
	}
	if cfg.Strategy == "" {
		cfg.Strategy = StrategySummarize
	}

	cacheStrat, ok := ProviderCacheStrategies[cfg.ProviderName]
	if !ok {
		cacheStrat = CacheStrategy{}
	}

	snipCfg := cfg.Snip
	if snipCfg == (SnipConfig{}) {
		snipCfg = DefaultSnipConfig()
	}

	attachCfg := cfg.Attachment
	if attachCfg == (AttachmentEvictionConfig{}) {
		attachCfg = DefaultAttachmentEvictionConfig()
	}

	return &Optimizer{
		systemPrompt:      cfg.SystemPrompt,
		providerName:      cfg.ProviderName,
		modelInfo:         cfg.ModelInfo,
		compactThreshold:  cfg.CompactThreshold,
		strategy:          cfg.Strategy,
		maxCompactTokens:  cfg.MaxCompactTokens,
		cacheStrategy:     cacheStrat,
		stats:             Stats{},
		snipConfig:        snipCfg,
		snipFilter:        NewSnipFilter(snipCfg),
		attachCfg:         attachCfg,
		compactionSummary: cfg.PresetSummary,
	}
}

// NewWithModel is a convenience wrapper for backward compatibility.
func NewWithModel(modelInfo types.ModelInfo, systemPrompt string) *Optimizer {
	return New(Config{ModelInfo: modelInfo, SystemPrompt: systemPrompt})
}

// SetSystemPrompt replaces the immutable system prompt. Used by the engine to
// inject a session's long goal on every turn. No-op when unchanged so the
// provider cache prefix stays stable between turns.
func (o *Optimizer) SetSystemPrompt(p string) {
	if p == "" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.systemPrompt == p {
		return
	}
	o.systemPrompt = p
}

// SetTools records the tool schemas (part of the immutable prefix).
func (o *Optimizer) SetTools(tools []types.ToolDef) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.toolSchemas = tools
}

// AddMessage appends a message — never mutates existing entries.
func (o *Optimizer) AddMessage(msg types.Message) {
	o.mu.Lock()
	defer o.mu.Unlock()

	// When a new user message arrives, fold the previous turn's tool
	// results into compact placeholders (Volatile Scratch) and evict
	// stale multimodal attachments beyond the keep budget.
	if msg.Role == types.RoleUser {
		o.foldVolatileLocked()
		o.evictAttachmentsLocked()
		o.turnStartIdx = len(o.messageLog)
	}

	// Compress large tool results to save tokens
	if msg.Role == types.RoleTool && len(msg.Content) > 4000 {
		msg.Content = CompressToolResult(msg.Content, 4000)
	}

	o.messageLog = append(o.messageLog, msg)
}

// foldVolatileLocked scans the turn starting at turnStartIdx and collapses
// intermediate tool results into short [tool: name → N bytes] placeholders.
// The last assistant message of the turn is always kept intact.
func (o *Optimizer) foldVolatileLocked() {
	if o.turnStartIdx <= 0 || o.turnStartIdx >= len(o.messageLog) {
		return
	}

	// Walk backward to find the last assistant block after the last tool
	// call — that is the "terminal" assistant message whose content should
	// be kept.
	lastFinalStart := -1
	for i := len(o.messageLog) - 1; i >= o.turnStartIdx; i-- {
		m := o.messageLog[i]
		if m.Role == types.RoleAssistant && m.Content != "" && len(m.ToolCalls) == 0 {
			lastFinalStart = i
			break
		}
	}

	// If no final assistant text was found, keep everything as-is (the
	// turn may still be in progress or was just a plain text response).
	if lastFinalStart < 0 {
		return
	}

	// Fold everything between turnStartIdx and lastFinalStart:
	//   - tool_result messages → placeholders
	//   - assistant messages with tool calls → stripped (the result carries
	//     the context, not the call)
	// The final assistant message content is kept.
	for i := o.turnStartIdx; i < lastFinalStart; i++ {
		m := &o.messageLog[i]
		if m.Role == types.RoleTool {
			if len(m.Content) > 80 {
				bytes := len(m.Content)
				o.stats.TokensSaved += bytes / 4 // rough estimate
				m.Content = fmt.Sprintf("[tool result: %d bytes, folded]", bytes)
			}
		} else if m.Role == types.RoleAssistant {
			// Non-terminal assistant messages had tool calls.
			// Strip their generated text since it's been superseded
			// by later tool results and the terminal message.
			if len(m.ToolCalls) > 0 {
				m.Content = ""
			}
		}
	}
}

// ReplaceMessages swaps the entire conversation log (keeping stats and the
// immutable prefix intact). Used by the hard /budget guard: when TrimToBudget
// drops older turns, the cached optimizer must be brought in line with the
// trimmed set instead of holding the full transcript.
func (o *Optimizer) ReplaceMessages(msgs []types.Message) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.messageLog = append([]types.Message(nil), msgs...)
	o.turnStartIdx = len(o.messageLog)
}

// RecordUsage updates running stats.
func (o *Optimizer) RecordUsage(usage types.TokenUsage, cost float64, startTime time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.stats.PromptTokens += usage.PromptTokens
	o.stats.CompletionTokens += usage.CompletionTokens
	o.stats.TotalTokens += usage.TotalTokens
	o.stats.CacheHitTokens += usage.CacheHitTokens
	o.stats.CacheWriteTokens += usage.CacheWriteTokens
	o.stats.EstimatedCost += cost

	// Cache hit rate = cache-hit tokens / all input tokens that had to be
	// processed (uncached prompt + cache writes + cache hits). The old
	// formula omitted CacheHitTokens from the denominator, which understated
	// the rate for every provider that reports hits separately from the
	// prompt total (Anthropic reports input_tokens WITHOUT cache reads, so
	// the old denominator was near-total but wrong for any provider that
	// includes hits in prompt_tokens).
	totalInput := o.stats.PromptTokens + o.stats.CacheWriteTokens + o.stats.CacheHitTokens
	if totalInput > 0 {
		o.stats.CacheHitRate = float64(o.stats.CacheHitTokens) / float64(totalInput)
	}

	o.stats.Rounds = append(o.stats.Rounds, RoundStat{
		Turn:       len(o.stats.Rounds) + 1,
		Prompt:     usage.PromptTokens,
		Completion: usage.CompletionTokens,
		CacheHit:   usage.CacheHitTokens,
		Cost:       cost,
		Duration:   time.Since(startTime),
	})
}

// BuildPrefix constructs the immutable prefix.
func (o *Optimizer) BuildPrefix() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buildPrefixLocked()
}

func (o *Optimizer) buildPrefixLocked() string {
	var sb strings.Builder
	sb.WriteString(o.systemPrompt)

	// NOTE: compactionSummary is deliberately NOT included here so the
	// system prefix (system prompt + tool defs) remains immutable across
	// compactions. If compactionSummary changed the prefix, every provider
	// cache strategy (DeepSeek stable-prefix, Anthropic cache_control)
	// would lose the cached prefix on every compaction — i.e. the worst
	// possible moment for a cache miss.
	//
	// Instead, the compaction summary is injected as a separate system
	// message at position 0 in CompactRequest(). This makes it part of the
	// conversation log, NOT the prefix, so the immutable prefix stays
	// cached across compactions.
	//
	// Tool definitions are NOT listed here: they are already sent natively
	// via the provider `tools` array (see engine.go CompactRequest wiring).
	// A plain-text duplicate listing would only re-bill ~300-600 tokens of
	// fixed input on every request while adding nothing the schema array
	// doesn't already tell the model.

	return sb.String()
}

// ShouldCompact returns true if estimated tokens exceed the threshold.
func (o *Optimizer) ShouldCompact() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.shouldCompactLocked()
}

func (o *Optimizer) shouldCompactLocked() bool {
	estimated := o.estimateTokensLocked()
	limit := o.modelInfo.ContextWindow
	if limit <= 0 {
		limit = 128000
	}
	threshold := int(float64(limit) * o.compactThreshold)
	if o.maxCompactTokens > 0 && threshold > o.maxCompactTokens {
		// Clamp to the effective ceiling so huge-window models don't grow
		// unbounded before compaction fires.
		threshold = o.maxCompactTokens
	}
	return estimated >= threshold
}

// CompactRequest builds a chat request with optimal cache hints.
func (o *Optimizer) CompactRequest(input string) []types.Message {
	o.mu.Lock()
	defer o.mu.Unlock()

	// Compact FIRST, then snapshot. The previous order (filter → compact →
	// send the pre-compaction snapshot) meant every mid-conversation
	// compaction still sent the full, pre-compaction message log: the
	// outgoing request did not shrink (it only gained the summary message),
	// while internal stats claimed tokens had been saved. Snapshotting after
	// compactLocked() is what makes mid-stream compaction actually reduce
	// the outgoing payload.
	if o.shouldCompactLocked() {
		o.compactLocked()
	}

	// Apply snip filter after compaction (zero-cost removal of useless turns)
	filtered := o.filterMessages(o.messageLog)

	// Compaction summary is injected as position 0 so it does NOT break
	// the immutable prefix (system prompt + tool defs) when it changes.
	messages := make([]types.Message, 0, len(filtered)+2)
	if o.compactionSummary != "" {
		messages = append(messages, types.Message{
			Role:    types.RoleSystem,
			Content: "## Previous Conversation Summary\n" + o.compactionSummary,
		})
	}
	messages = append(messages, filtered...)

	if input != "" {
		messages = append(messages, types.Message{
			Role:      types.RoleUser,
			Content:   input,
			Timestamp: time.Now(),
		})
	}

	return messages
}

// compactLocked performs smart compaction on the message log.
// MUST be called with mu held.
func (o *Optimizer) compactLocked() {
	if len(o.messageLog) <= 4 {
		return
	}

	originalTokens := o.estimateTokensLocked()
	originalCount := len(o.messageLog)

	switch o.strategy {
	case StrategySummarize:
		o.summarizeLocked()
	case StrategyDrop:
		o.dropOldestLocked()
	default:
		return
	}

	compressedTokens := o.estimateTokensLocked()
	saved := originalTokens - compressedTokens
	if saved > 0 {
		o.stats.TokensSaved += saved
	}
	o.stats.CompactionsDone++

	o.stats.Rounds = append(o.stats.Rounds, RoundStat{
		Turn:       -1, // compaction round
		Prompt:     originalTokens,
		Completion: compressedTokens,
	})
	_ = originalCount
}

// summarizeLocked generates a structured summary of old messages and replaces
// them. Unlike free-text summarization, it fills a FIXED 9-segment template
// so the critical information is never dropped by the model's whim (本书
// ch.25: "结构化压缩比自由总结可靠得多。给它一个明确的模板，哪些信息必须
// 保留、按什么格式组织，结果会好得多")。Segments:
//
//	目标 · 进展 · 已改动文件 · 关键决策 · 工具模式 · 当前待办
//	约束/边界 · 已知坑 · 用户偏好
func (o *Optimizer) summarizeLocked() {
	keepFrom := len(o.messageLog) - 6
	if keepFrom < 2 {
		keepFrom = 2
	}

	oldMessages := o.messageLog[:keepFrom]
	recentMessages := o.messageLog[keepFrom:]

	// 9-segment extraction. Each bucket is deterministic: it inspects the
	// concrete message text rather than delegating to a free-form summary.
	//
	// Rolling merge: when an earlier compaction already produced a summary,
	// re-parse it as the prior state instead of discarding it — the old code
	// overwrote compactionSummary wholesale, so the SECOND compaction erased
	// everything the first one had archived (goal, decisions, files, known
	// pitfalls). New evidence wins per bucket; prior items are appended after
	// the fresh ones (Render keeps only the leading N per segment, so stale
	// detail ages out naturally while the latest stays visible).
	prior := (*summarySegments)(nil)
	if o.compactionSummary != "" {
		prior = parseSummarySegments(o.compactionSummary)
	}
	seg := newSummarySegments()

	for _, msg := range oldMessages {
		switch msg.Role {
		case types.RoleUser:
			trimmed := strings.TrimSpace(msg.Content)
			if trimmed != "" {
				if len(trimmed) > 200 {
					trimmed = trimmed[:200] + "..."
				}
				// The first user turn is the goal; later non-trivial user
				// turns are progress corrections.
				if seg.goal == "" && !strings.HasPrefix(trimmed, "[") {
					seg.goal = trimmed
				} else if len(trimmed) > 1 {
					seg.progress = append(seg.progress, trimmed)
				}
			}
		case types.RoleTool:
			seg.toolCount++
			for _, sig := range extractToolSignals(msg.Content) {
				switch sig.kind {
				case "file":
					seg.files = appendUnique(seg.files, sig.text)
				case "decision":
					seg.decisions = appendUnique(seg.decisions, sig.text)
				case "blocker":
					seg.blockers = appendUnique(seg.blockers, sig.text)
				}
			}
		case types.RoleAssistant:
			if len(msg.ToolCalls) > 0 {
				for _, tc := range msg.ToolCalls {
					if !containsStr(seg.toolPattern, tc.Name) {
						seg.toolPattern = append(seg.toolPattern, tc.Name)
					}
				}
				continue
			}
			if c := strings.TrimSpace(msg.Content); c != "" {
				seg.progress = append(seg.progress, firstN(c, 160))
			}
		case types.RoleSystem:
			// Engine notices (memory writes, budget guard) carry facts too —
			// dropping them silently loses "what the system told the user".
			if c := strings.TrimSpace(msg.Content); c != "" {
				seg.progress = append(seg.progress, firstN(c, 160))
			}
		}
	}

	// Fold the prior summary in AFTER collecting the fresh segments: fresh
	// items come first in every list (they are the most recent state), prior
	// items follow as history. goal is the one segment where the PRIOR value
	// wins unconditionally — the original task statement is immutable; a
	// later window's first user message (e.g. a huge pasted blob) must not
	// hijack the goal slot, it belongs in progress.
	if prior != nil {
		seg.progress = appendUniqueEach(seg.progress, prior.progress)
		seg.files = appendUniqueEach(seg.files, prior.files)
		seg.decisions = appendUniqueEach(seg.decisions, prior.decisions)
		seg.blockers = appendUniqueEach(seg.blockers, prior.blockers)
		seg.toolPattern = appendUniqueEach(seg.toolPattern, prior.toolPattern)
		seg.toolCount += prior.toolCount
		if prior.goal != "" {
			seg.goal = prior.goal
		}
	}

	o.compactionSummary = seg.Render()
	// Zero the discarded prefix so the shared backing array doesn't pin the
	// old message payloads alive after compaction.
	clear(o.messageLog[:keepFrom])
	o.messageLog = recentMessages
}

// summarySegments holds the 9 structured buckets for a compaction summary.
type summarySegments struct {
	goal        string
	progress    []string
	files       []string
	decisions   []string
	toolPattern []string
	toolCount   int
	blockers    []string
}

func newSummarySegments() *summarySegments {
	return &summarySegments{}
}

// parseSummarySegments reverses Render() back into segment buckets so a later
// compaction can rolling-merge with the previous summary instead of replacing
// it. It is best-effort: lines that match no segment header (e.g. a seeded
// PresetSummary or a truncated tail) are preserved as progress lines so free-
// form history still survives the merge instead of being dropped.
func parseSummarySegments(s string) *summarySegments {
	seg := newSummarySegments()
	for _, raw := range strings.Split(s, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case line == "" || strings.HasPrefix(line, "Previous conversation"):
			continue
		case strings.HasPrefix(line, "目标: "):
			seg.goal = strings.TrimSpace(strings.TrimPrefix(line, "目标: "))
		case strings.HasPrefix(line, "进展: "):
			seg.progress = splitAndTrim(strings.TrimPrefix(line, "进展: "), " | ")
		case strings.HasPrefix(line, "已改动文件: "):
			seg.files = splitAndTrim(strings.TrimPrefix(line, "已改动文件: "), ", ")
		case strings.HasPrefix(line, "关键决策: "):
			seg.decisions = splitAndTrim(strings.TrimPrefix(line, "关键决策: "), ", ")
		case strings.HasPrefix(line, "工具模式: "):
			seg.toolPattern = splitAndTrim(strings.TrimPrefix(line, "工具模式: "), ", ")
		case strings.HasPrefix(line, "已执行工具 "):
			fmt.Sscanf(line, "已执行工具 %d 次", &seg.toolCount)
		case strings.HasPrefix(line, "已知坑: "):
			seg.blockers = splitAndTrim(strings.TrimPrefix(line, "已知坑: "), " | ")
		default:
			seg.progress = appendUnique(seg.progress, firstN(line, 160))
		}
	}
	return seg
}

// splitAndTrim splits s by sep, dropping empty pieces (Render omits empty
// segments, so "" pieces only appear from odd joins and would render back
// as stray separators).
func splitAndTrim(s, sep string) []string {
	parts := strings.Split(s, sep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// appendUniqueEach appends every src item not already in dst (order kept).
func appendUniqueEach(dst, src []string) []string {
	for _, v := range src {
		dst = appendUnique(dst, v)
	}
	return dst
}

// toolSignal is a lightweight structured extraction from a tool result.
type toolSignal struct {
	kind string // "file" | "decision" | "blocker"
	text string
}

// extractToolSignals guesses what a tool result contributed. It favours simple
// deterministic heuristics — file edits, denials, and errors — so the 9-segment
// summary keeps the "what changed / what broke" facts instead of raw bytes.
func extractToolSignals(content string) []toolSignal {
	var sigs []toolSignal
	c := strings.TrimSpace(content)
	if c == "" {
		return sigs
	}

	switch {
	case strings.Contains(c, "Edited "):
		i := strings.Index(c, "Edited ")
		rest := c[i+len("Edited "):]
		file := rest
		if j := strings.IndexAny(rest, " \n"); j > 0 {
			file = rest[:j]
		}
		sigs = append(sigs, toolSignal{kind: "file", text: file})
	case strings.Contains(c, "Permission denied") || strings.Contains(c, "denied by"):
		sigs = append(sigs, toolSignal{kind: "blocker", text: firstN(c, 120)})
	case strings.Contains(c, "FAIL") || strings.Contains(c, "failed") || strings.Contains(c, "error"):
		sigs = append(sigs, toolSignal{kind: "blocker", text: firstN(c, 120)})
	case strings.Contains(c, "PASS") || strings.Contains(c, "ok"):
		sigs = append(sigs, toolSignal{kind: "decision", text: "tests passing"})
	}
	return sigs
}

// Render emits the 9-segment summary as a compact structured block, omitting
// empty sections so the output stays small (token-saving).
func (s *summarySegments) Render() string {
	var b []string
	if s.goal != "" {
		b = append(b, "目标: "+firstN(s.goal, 160))
	}
	if len(s.progress) > 0 {
		b = append(b, "进展: "+joinUnique(s.progress, 4))
	}
	if len(s.files) > 0 {
		b = append(b, "已改动文件: "+strings.Join(s.files, ", "))
	}
	if len(s.decisions) > 0 {
		b = append(b, "关键决策: "+strings.Join(s.decisions, ", "))
	}
	if len(s.toolPattern) > 0 {
		b = append(b, "工具模式: "+strings.Join(s.toolPattern, ", "))
	}
	if s.toolCount > 0 {
		b = append(b, fmt.Sprintf("已执行工具 %d 次", s.toolCount))
	}
	if len(s.blockers) > 0 {
		b = append(b, "已知坑: "+strings.Join(s.blockers, " | "))
	}
	out := "Previous conversation (structured):\n" + strings.Join(b, "\n")
	if len(out) > 800 {
		out = out[:800] + "..."
	}
	return out
}

func appendUnique(dst []string, v string) []string {
	if v == "" || containsStr(dst, v) {
		return dst
	}
	return append(dst, v)
}

func containsStr(hay []string, needle string) bool {
	for _, h := range hay {
		if h == needle {
			return true
		}
	}
	return false
}

func joinUnique(in []string, max int) string {
	var out []string
	for _, v := range in {
		if !containsStr(out, v) {
			out = append(out, v)
		}
		if len(out) >= max {
			break
		}
	}
	return strings.Join(out, " | ")
}

// firstN returns the first n runes of s, or the whole string if it is
// shorter. Used to keep summary segments within a bounded size.
func firstN(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "..."
}

// dropOldestLocked drops the oldest N messages, keeping the most recent.
func (o *Optimizer) dropOldestLocked() {
	keepFrom := len(o.messageLog) - 10
	if keepFrom < 2 {
		return
	}

	// Don't drop if it would break tool call/result pairing
	for keepFrom > 2 {
		msg := o.messageLog[keepFrom]
		if msg.Role == types.RoleTool || msg.Role == types.RoleAssistant {
			keepFrom-- // keep tool-related messages together
		} else {
			break
		}
	}

	clear(o.messageLog[:keepFrom])
	o.messageLog = o.messageLog[keepFrom:]
}

// BuildCacheBreakpoints returns indices of messages where cache breakpoints should go.
func (o *Optimizer) BuildCacheBreakpoints() []int {
	o.mu.Lock()
	defer o.mu.Unlock()

	if !o.cacheStrategy.StablePrefix && !o.cacheStrategy.MarkSystem {
		return nil
	}

	var breakpoints []int

	// First breakpoint after the system prefix (index 0 represents the prefix)
	breakpoints = append(breakpoints, 0)

	// For stable prefix providers, add a breakpoint after every 20 messages
	if o.cacheStrategy.StablePrefix {
		for i := 20; i < len(o.messageLog); i += 20 {
			breakpoints = append(breakpoints, i)
		}
	}

	return breakpoints
}

// Stats returns a snapshot of current statistics.
func (o *Optimizer) Stats() Stats {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := o.stats
	// EstimatedSavedCost approximates how much would have been spent on the
	// cache-hit tokens had they NOT been served from the prefix cache. It is
	// derived from the actual cost and the cache-hit rate so the dashboard can
	// show a single, consistent "saved amount" figure without re-deriving it
	// on the client (the old client-side formula was unstable near rate=1).
	if s.CacheHitRate < 1 {
		denom := 1 - s.CacheHitRate
		if denom < 0.01 {
			denom = 0.01
		}
		s.EstimatedSavedCost = s.EstimatedCost * s.CacheHitRate / denom
	}
	return s
}

// CompactionSummary returns the current compaction summary.
func (o *Optimizer) CompactionSummary() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.compactionSummary
}

// SetCompactThreshold adjusts the fraction of the model context window that
// triggers compaction (0 < f <= 1; invalid values are ignored). The engine
// calls this from its auto-compact config (tools.auto_compact_pct) so the
// threshold is configurable without recreating the optimizer. It only moves
// a numeric threshold — no message bytes change, so the provider cache prefix
// stays intact.
func (o *Optimizer) SetCompactThreshold(f float64) {
	if f <= 0 || f > 1 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.compactThreshold = f
}

// AutoCompact runs the existing compaction pipeline (Level 0-3: snip is
// applied per-request, summarize/drop by strategy) when the estimated context
// has reached the compaction threshold. It returns the estimated tokens saved
// and whether compaction actually happened. Like CompactRequest it never
// touches the immutable cache prefix (system prompt + tool defs + cached
// summary live outside messageLog), and callers should invoke it at a turn
// boundary so the in-flight user turn is never folded into the summary.
func (o *Optimizer) AutoCompact() (saved int, did bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.shouldCompactLocked() {
		return 0, false
	}
	before := o.estimateTokensLocked()
	o.compactLocked()
	after := o.estimateTokensLocked()
	if after >= before {
		return 0, false
	}
	return before - after, true
}

// EstimateTokens provides a more accurate token count estimate.
func (o *Optimizer) EstimateTokens() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.estimateTokensLocked()
}

func (o *Optimizer) estimateTokensLocked() int {
	total := countTokens(o.buildPrefixLocked())

	// Native tool definitions are billed as input on every request but were
	// previously not counted, so compaction fired systematically late
	// (small-window models could hit 400 before the threshold was reached).
	// Schema JSON (name + description + parameters) is the dominant part.
	for _, t := range o.toolSchemas {
		total += countTokens(t.Name) + countTokens(t.Description)
		if t.Parameters != nil {
			if raw, err := json.Marshal(t.Parameters); err == nil {
				total += countTokens(string(raw))
			}
		}
	}

	for _, m := range o.messageLog {
		total += countTokens(m.Content)
		for _, att := range m.Attachments {
			total += EstimateAttachmentTokens(att)
		}
		for _, tc := range m.ToolCalls {
			total += countTokens(tc.Arguments)
			if tc.Result != nil {
				total += countTokens(tc.Result.Content)
			}
		}
	}

	return total
}

// countTokens provides a character-based heuristic for token counting.// Handles both CJK characters (~0.6 tokens/char) and ASCII (~0.25 tokens/char).
func countTokens(s string) int {
	ascii := 0
	cjk := 0

	for _, r := range s {
		if r <= 127 {
			ascii++
		} else if isCJK(r) {
			cjk++
		} else {
			ascii++
		}
	}

	// Token estimator: ~4 ASCII chars/token, ~1.5 CJK chars/token
	tokens := int(math.Ceil(float64(ascii)/4.0 + float64(cjk)/1.5))
	return tokens
}

func isCJK(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0x20000 && r <= 0x2A6DF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0x3000 && r <= 0x303F) // CJK punctuation
}

// CompressToolResult truncates large tool outputs, keeping head and tail with
// an elision marker ("[... N chars omitted ...]"). Exported so tool-side
// output caps (bash) can reuse the same head+tail elision style as the
// Level 4 budget pipeline before the engine-level budget enforcer sees it.
func CompressToolResult(content string, maxLen int) string {
	if len(content) <= maxLen {
		return content
	}

	headLen := maxLen * 7 / 10
	tailLen := maxLen - headLen - 50

	head := content[:headLen]
	// Find last newline in head for clean cut
	if idx := strings.LastIndex(head, "\n"); idx > headLen/2 {
		head = content[:idx]
		headLen = idx
	}

	tail := content[len(content)-tailLen:]
	if idx := strings.Index(tail, "\n"); idx > 0 {
		tail = tail[idx+1:]
	}

	omitted := content[headLen : len(content)-tailLen]
	omittedChars := utf8.RuneCountInString(omitted)

	return fmt.Sprintf("%s\n\n[... %d chars omitted ...]\n\n%s", head, omittedChars, tail)
}
