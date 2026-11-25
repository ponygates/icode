package conversation

import (
	"io"
	"log/slog"
	"time"

	"github.com/ponygates/icode/internal/llm/tokenopt"
	"github.com/ponygates/icode/internal/types"
)

// Structured local diagnostics. Messages intentionally exclude prompts,
// tool arguments, file contents, and tool output: a stuck-turn log should say
// which tool was running and for how long without becoming a second copy of
// the user's source code or secrets.

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// SetLogger injects the local structured logger. Nil restores the quiet
// discard default used by tests and embedders.
func (e *Engine) SetLogger(l *slog.Logger) {
	if l == nil {
		l = discardLogger()
	}
	e.mu.Lock()
	e.logger = l
	e.mu.Unlock()
}

func (e *Engine) logLogger() *slog.Logger {
	e.mu.Lock()
	l := e.logger
	e.mu.Unlock()
	if l == nil {
		return discardLogger()
	}
	return l
}

func (e *Engine) logTurnStart(sessionID, model, provider string) {
	e.logLogger().Info("turn_start",
		"session_id", sessionID,
		"model", model,
		"provider", provider,
	)
}

func (e *Engine) logTurnEnd(sessionID, model, provider string, opt *tokenopt.Optimizer, dur time.Duration) {
	attrs := []any{
		"session_id", sessionID,
		"model", model,
		"provider", provider,
		"duration_ms", dur.Milliseconds(),
	}
	if opt != nil {
		st := opt.Stats()
		attrs = append(attrs,
			"rounds", len(st.Rounds),
			"total_tokens", st.TotalTokens,
			"prompt_tokens", st.PromptTokens,
			"completion_tokens", st.CompletionTokens,
			"cache_hit_tokens", st.CacheHitTokens,
			"estimated_cost", st.EstimatedCost,
		)
	}
	e.logLogger().Info("turn_end", attrs...)
}

func (e *Engine) logModelRoundStart(sessionID string, model types.ModelInfo, round int) {
	e.logLogger().Info("model_round_start",
		"session_id", sessionID,
		"model", model.ID,
		"provider", model.Provider,
		"round", round,
	)
}

func (e *Engine) logModelRoundEnd(sessionID string, model types.ModelInfo, round int, event types.StreamEvent, start time.Time) {
	u := event.Meta.Usage
	e.logLogger().Info("model_round_end",
		"session_id", sessionID,
		"model", model.ID,
		"provider", model.Provider,
		"round", round,
		"finish_reason", event.Meta.FinishReason,
		"prompt_tokens", u.PromptTokens,
		"completion_tokens", u.CompletionTokens,
		"total_tokens", u.TotalTokens,
		"cache_hit_tokens", u.CacheHitTokens,
		"cache_write_tokens", u.CacheWriteTokens,
		"latency_ms", time.Since(start).Milliseconds(),
	)
}

func (e *Engine) logModelRoundError(sessionID string, model types.ModelInfo, round int, dur time.Duration) {
	e.logLogger().Error("model_round_error",
		"session_id", sessionID,
		"model", model.ID,
		"provider", model.Provider,
		"round", round,
		"latency_ms", dur.Milliseconds(),
	)
}

func (e *Engine) logToolStart(sessionID string, tc types.ToolCall) {
	e.logLogger().Info("tool_start",
		"session_id", sessionID,
		"tool", tc.Name,
		"tool_call_id", tc.ID,
	)
}

func (e *Engine) logToolEnd(sessionID string, tc types.ToolCall, res *types.ToolResult, dur time.Duration) {
	success, denied, kind := false, false, "nil_result"
	if res != nil {
		success, denied = res.Success, res.Denied
		kind = "ok"
		if res.Denied {
			kind = "denied"
		} else if !res.Success {
			kind = "error"
		}
	}
	e.logLogger().Info("tool_end",
		"session_id", sessionID,
		"tool", tc.Name,
		"tool_call_id", tc.ID,
		"success", success,
		"denied", denied,
		"result_kind", kind,
		"duration_ms", dur.Milliseconds(),
	)
}
