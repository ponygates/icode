package conversation

import (
	"context"
	"fmt"
	"math/rand"
	"time"

	"github.com/ponygates/icode/internal/llm/tokenopt"
	"github.com/ponygates/icode/internal/types"
)

// midStreamMaxRetries bounds how many times a mid-stream failure with zero
// output fails over before the error is surfaced. Each retry switches to a
// DIFFERENT model (tried-set), so the bound is really "number of fallback
// hops", not a loop over one dead endpoint.
const midStreamMaxRetries = 3

// midStreamResilience wraps a provider event stream: a mid-stream EventError
// with NO output yet transparently fails over to the next fallback model,
// so a dropped connection no longer kills a turn that produced nothing.
//
// Once text/tools started flowing the error is forwarded unchanged — the
// consumer-side partial-persist guarantee takes over, and silently redoing
// streamed output would duplicate (and re-bill) work the user already saw.
// The user can type 「继续」 to resume from the preserved partial instead.
//
// Retry failures inside the wrapper go through chatStreamTry with a growing
// tried-set: the primary that just died mid-stream is never re-picked, and
// the fallback notice ("已切换备用模型") is injected as an EventSystem so
// raw-mode TUI and desktop both see the switch.
func (e *Engine) midStreamResilience(
	ctx context.Context,
	sessionID string,
	messages []types.Message,
	modelID string,
	primary types.Provider,
	modelInfo types.ModelInfo,
	opt *tokenopt.Optimizer,
	eventCh <-chan types.StreamEvent,
) <-chan types.StreamEvent {
	out := make(chan types.StreamEvent, 64)
	go func() {
		defer close(out)
		current := eventCh
		tried := map[string]bool{modelID: true}
		produced := false // any text/thinking/tool already forwarded to out
		retries := 0
	outer:
		for current != nil {
			for ev := range current {
				switch ev.Type {
				case types.EventText, types.EventThinking:
					if ev.Content != "" || ev.Signature != "" {
						produced = true
					}
					out <- ev
				case types.EventToolUse, types.EventPlanProposal, types.EventModeChanged:
					produced = true
					out <- ev
				case types.EventError:
					if produced || retries >= midStreamMaxRetries || ctx.Err() != nil {
						// Either we cannot safely redo (output already seen),
						// or the retry budget is spent — surface the failure.
						out <- ev
						return
					}
					retries++
					next, notice, err := e.chatStreamTry(ctx, sessionID, messages, modelID, primary, modelInfo, opt, tried, ev.Content)
					if err != nil {
						// No fallback left: forward the ORIGINAL stream error —
						// it names the model the user was actually watching.
						out <- ev
						return
					}
					if notice != "" {
						select {
						case out <- types.StreamEvent{Type: types.EventSystem, Content: notice}:
						case <-ctx.Done():
							return
						}
					}
					current = next
					continue outer
				default:
					out <- ev
					if ev.Type == types.EventDone {
						return
					}
				}
			}
			// Stream closed without EventDone — treat as natural end (the
			// provider contract always sends Done; defensive only).
			return
		}
	}()
	return out
}

// chatStreamTry is the raw stream-building chain: primary → fallback models →
// rate-limit retry. It NEVER wraps the returned stream with resilience (the
// caller does), so retries from inside midStreamResilience cannot nest into
// wrap-of-wrap recursion.
//
// tried carries model IDs that must be skipped — non-nil only when invoked
// from midStreamResilience; the successful candidate is recorded so the next
// hop skips it too. prevErr is the mid-stream failure that triggered the
// retry (empty on the initial build): with no build error the fallback notice
// would otherwise have no cause to name.
func (e *Engine) chatStreamTry(
	ctx context.Context,
	sessionID string,
	messages []types.Message,
	modelID string,
	primary types.Provider,
	modelInfo types.ModelInfo,
	opt *tokenopt.Optimizer,
	tried map[string]bool,
	prevErr string,
) (<-chan types.StreamEvent, string, error) {
	type modelTry struct {
		modelID      string
		providerName string
		modelInfo    types.ModelInfo
		provider     types.Provider // nil = reuse primary
		isFallback   bool
		// wire is the model string sent on the API wire. For user-defined
		// custom models the registry key (modelID) is "provider/model_id"
		// while the API expects the bare model_id — WireModel() translates.
		wire string
	}
	// The primary entry MUST use the routed modelID: when the smart router
	// engaged (session model ""/auto) it differs from sess.ModelID.
	modelsToTry := []modelTry{
		{modelID: modelID, providerName: modelInfo.Provider, modelInfo: modelInfo, wire: modelInfo.WireModel()},
	}
	for _, fb := range e.fallbackModels {
		if fb == modelID {
			continue
		}
		p, mi, err := e.providerReg.ResolveModel(fb)
		if err == nil {
			modelsToTry = append(modelsToTry, modelTry{
				modelID: fb, providerName: mi.Provider, modelInfo: mi,
				provider: p, isFallback: true, wire: mi.WireModel(),
			})
		}
	}

	var lastErr error
	var fallbackMsg string
	for _, mt := range modelsToTry {
		if tried[mt.modelID] {
			continue
		}
		// The switch notice names a cause: the build error when the primary
		// failed to connect, or the mid-stream failure that triggered this
		// retry (a stream that built fine but died producing nothing).
		cause := prevErr
		if lastErr != nil {
			cause = friendlyModelError(lastErr)
		}
		if mt.isFallback && cause != "" {
			// The notice travels through the event stream (a raw-mode TUI owns
			// stdout; desktop can only show it as an event).
			fallbackMsg = fmt.Sprintf("⚠️ 主模型不可用，已切换备用模型 %s（原因：%s）", mt.modelID, cause)
		}
		p := mt.provider
		if p == nil {
			p = primary
		}
		build := func() (<-chan types.StreamEvent, error) {
			// Resolved per candidate: a fallback model carries its own
			// overrides, so switching models must not inherit the primary's.
			temperature, topP, modelMaxOut := e.applyModelParams(mt.modelInfo)
			return p.ChatStream(ctx, types.ChatRequest{
				SessionID: sessionID,
				// Prompt-injection fence: tool results travel as
				// <untrusted_content> data, never as instructions. Applied
				// here (the single choke point for every model call, first
				// round and tool continuations alike) so persisted history
				// stays raw for the UI and a resumed session regains the
				// fence on its next call automatically.
				Messages:         fenceUntrustedToolOutputs(messages),
				Model:            mt.wire,
				ProviderName:     mt.providerName,
				SystemPrompt:     opt.BuildPrefix(),
				Tools:            e.toolReg.ListDefs(),
				MaxTokens:        orMaxTokens(e.maxTokens, modelMaxOut),
				Temperature:      temperature,
				TopP:             topP,
				CacheBreakpoints: opt.BuildCacheBreakpoints(),
				Thinking:         e.thinkingConfig(),
				CacheTTL:         e.cacheTTL,
			})
		}
		eventCh, err := build()
		if err == nil {
			tried[mt.modelID] = true
			return eventCh, fallbackMsg, nil
		}
		if isRateLimitError(err) {
			for attempt := 1; attempt <= 2 && err != nil; attempt++ {
				// Prefer the provider's own Retry-After hint: the server knows
				// when its window resets, so waiting exactly that long beats
				// guessing — too short re-fails and deepens the limit, too long
				// stalls a turn that was already ready to go. Fall back to
				// exponential backoff with jitter when no hint was given: a
				// fixed schedule makes thundering herds the moment a provider
				// recovers.
				base := time.Duration(15*(1<<(attempt-1))) * time.Second
				if hint := rateLimitRetryAfter(err); hint > 0 {
					base = clampRetryAfter(hint)
				}
				jitter := time.Duration(rand.Int63n(int64(base / 4)))
				select {
				case <-ctx.Done():
					attempt = 99 // abort retries
				case <-time.After(base + jitter):
					eventCh, err = build()
				}
			}
			if err == nil {
				tried[mt.modelID] = true
				return eventCh, fallbackMsg, nil
			}
		}
		tried[mt.modelID] = true
		lastErr = err
	}
	if len(modelsToTry) == 1 {
		return nil, "", fmt.Errorf("chat stream: %s", friendlyModelError(lastErr))
	}
	return nil, "", fmt.Errorf("all models failed, last: %s", friendlyModelError(lastErr))
}
