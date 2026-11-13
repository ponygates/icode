// Package anthropic implements the Anthropic Claude Provider using the native Messages API.
// Unlike OpenAI-compatible providers, Anthropic uses a different request/response format
// with explicit cache_control breakpoints for prompt caching.
package anthropic

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ponygates/icode/internal/netsec"

	"github.com/ponygates/icode/internal/types"
)

const (
	ProviderName     = "anthropic"
	DefaultBase      = "https://api.anthropic.com/v1"
	AnthropicVersion = "2023-06-01"
)

// Provider implements types.Provider for Anthropic Claude.
type Provider struct {
	mu         sync.RWMutex
	apiBase    string
	apiKey     string
	bearer     bool // the key field holds an OAuth subscription token, not an API key
	refreshFn  types.TokenRefresher
	httpClient *http.Client
	// timeout bounds non-streaming requests (whole-request deadline via the
	// request context) and the streaming first-byte wait (Transport
	// ResponseHeaderTimeout). Streaming bodies are bounded by an idle
	// watchdog instead — see New and readSSEStream.
	timeout time.Duration
	models  []types.ModelInfo
}

// New creates an Anthropic provider.
func New(apiKey, apiBase string) *Provider {
	if apiBase == "" {
		apiBase = DefaultBase
	}

	// Same timeout model as openai_compat (see its New for the rationale):
	// no whole-request client timeout — it kills long streaming replies —
	// instead the 120s bounds the first response (Transport headers
	// timeout), non-streaming Chat bounds itself via the request context,
	// and the streaming body is bounded by an idle watchdog (readSSEStream).
	tr := netsec.GuardedTransport(false)
	tr.ResponseHeaderTimeout = 120 * time.Second

	return &Provider{
		apiBase: apiBase,
		apiKey:  apiKey,
		timeout: 120 * time.Second,
		httpClient: &http.Client{
			Timeout:   0,
			Transport: tr,
		},
		models: DefaultModels(),
	}
}

func (p *Provider) Name() string                  { return ProviderName }
func (p *Provider) ListModels() []types.ModelInfo { return p.models }
func (p *Provider) SupportsCache() bool           { return true }

// BaseURL returns the effective API base URL. Diagnostics (doctor
// --network-only) use it to probe reachability without credentials.
func (p *Provider) BaseURL() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.apiBase
}

// SetModels updates the model list (called after a live catalog refresh).
func (p *Provider) SetModels(models []types.ModelInfo) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.models = models
}

// Defaults for a model discovered live but absent from the built-in catalogue.
// Anthropic's window is 200K, so that is the better guess here; the user can
// still edit it in the settings UI.
const (
	defaultFetchedContextWindow = 200000
	defaultFetchedMaxOutput     = 8192
)

// FetchModels queries Anthropic's /v1/models with the configured key and
// returns the models this account can actually use.
//
// The endpoint reports display_name, which labels far better than the raw id
// ("Claude Sonnet 4.5" vs "claude-sonnet-4-5-20250929"), so we keep it.
func (p *Provider) FetchModels(ctx context.Context) ([]types.ModelInfo, error) {
	p.mu.RLock()
	hasKey := p.apiKey != ""
	base := p.apiBase
	known := p.models
	p.mu.RUnlock()

	if !hasKey {
		return nil, fmt.Errorf("anthropic 未配置 API Key —— 请先在设置里填写 Key，再获取模型")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models?limit=1000", nil)
	if err != nil {
		return nil, fmt.Errorf("构造模型列表请求失败: %w", err)
	}
	p.setHeaders(req)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("获取模型列表失败: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("获取模型列表失败: HTTP %d — %s", resp.StatusCode, errBodyText(body))
	}

	var parsed struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析模型列表失败: %w", err)
	}
	if len(parsed.Data) == 0 {
		return nil, fmt.Errorf("anthropic 未返回任何模型")
	}

	// Reuse built-in metadata for models we already know about.
	byID := make(map[string]types.ModelInfo, len(known))
	for _, m := range known {
		byID[m.ID] = m
	}

	now := time.Now()
	out := make([]types.ModelInfo, 0, len(parsed.Data))
	for _, e := range parsed.Data {
		if e.ID == "" {
			continue
		}
		if m, ok := byID[e.ID]; ok {
			out = append(out, m)
			continue
		}
		name := e.DisplayName
		if name == "" {
			name = e.ID
		}
		out = append(out, types.ModelInfo{
			ID:              e.ID,
			Name:            name,
			Provider:        ProviderName,
			ContextWindow:   defaultFetchedContextWindow,
			MaxOutputTokens: defaultFetchedMaxOutput,
			Plans: []types.TokenPlan{{
				Name:        "default",
				Description: "由厂商 /models 实时获取；定价请以厂商为准",
			}},
			Capabilities: types.ModelCap{Tools: true, Streaming: true, JSONMode: true},
			UpdatedAt:    now,
		})
	}
	return out, nil
}

// SetCredentials updates the API key and base URL at runtime. Empty values are
// left unchanged. See openai_compat.BaseProvider for rationale.
func (p *Provider) SetCredentials(apiKey, apiBase string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if apiKey != "" {
		p.apiKey = apiKey
	}
	if apiBase != "" {
		p.apiBase = apiBase
	}
}

// SetSubscription implements types.OAuthCredentialProvider: a subscription
// token in the key field must travel as `Authorization: Bearer`, not in
// x-api-key, or the Messages API rejects it.
func (p *Provider) SetSubscription(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bearer = on
}

// SetTokenRefresher implements types.OAuthCredentialProvider.
func (p *Provider) SetTokenRefresher(fn types.TokenRefresher) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refreshFn = fn
}

// SetTimeout updates the HTTP client timeout at runtime (used when the desktop
// UI changes a provider's per-provider timeout). Values <= 0 reset to 120s.
func (p *Provider) SetTimeout(sec int) {
	if sec <= 0 {
		sec = 120
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.httpClient.Timeout = time.Duration(sec) * time.Second
}

func (p *Provider) Health(ctx context.Context) error {
	p.mu.RLock()
	base := p.apiBase
	p.mu.RUnlock()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	p.setHeaders(req)
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("health: HTTP %d — %s", resp.StatusCode, string(body))
	}
	return nil
}

// maxErrBody caps how much of a provider error body we echo into an error.
const maxErrBody = 400

// errBodyText trims and truncates a provider error body for error messages.
func errBodyText(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > maxErrBody {
		return s[:maxErrBody] + "…"
	}
	return s
}

// statusError converts a non-2xx response into the most specific error we can
// produce. For 429 it returns a typed types.RateLimitError carrying the
// server's own Retry-After hint — Anthropic advertises the reset via
// Retry-After and the anthropic-ratelimit-*-reset headers, and honouring that
// beats guessing a backoff.
func (p *Provider) statusError(prefix string, resp *http.Response, errBody []byte) error {
	if resp.StatusCode == http.StatusTooManyRequests {
		return &types.RateLimitError{
			Provider:   ProviderName,
			StatusCode: resp.StatusCode,
			RetryAfter: types.RetryAfterFromHeaders(resp.Header.Get),
			Body:       errBodyText(errBody),
		}
	}
	return fmt.Errorf("%s: HTTP %d — %s", prefix, resp.StatusCode, errBodyText(errBody))
}

// ============================================================================
// Chat — non-streaming Messages API
// ============================================================================

func (p *Provider) Chat(ctx context.Context, req types.ChatRequest) (*types.Message, error) {
	// Non-streaming keeps a whole-request deadline (classic 120s). The
	// client-level timeout is 0 now, so bound the request via its context.
	// An earlier parent deadline still wins.
	if p.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.timeout)
		defer cancel()
	}

	body, err := p.buildMessagesBody(req, false)
	if err != nil {
		return nil, err
	}

	p.mu.RLock()
	base := p.apiBase
	p.mu.RUnlock()
	httpReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/messages", body)
	sentKey, sentBearer := p.setHeaders(httpReq)

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("anthropic request: %w", err)
	}
	defer resp.Body.Close()

	// An expired subscription token surfaces here as 401: renew once and
	// replay. A second 401 falls through to the error path below — never a loop.
	if resp.StatusCode == http.StatusUnauthorized {
		if r2, err2, retried := p.retryAfter401(ctx, httpReq, sentKey, sentBearer); retried {
			resp.Body.Close()
			if err2 != nil {
				return nil, fmt.Errorf("anthropic request after refresh: %w", err2)
			}
			resp = r2
			defer resp.Body.Close()
		}
	}

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, p.statusError("anthropic", resp, errBody)
	}

	return p.parseMessagesResponse(resp.Body)
}

// ============================================================================
// ChatStream — streaming Messages API with SSE
// ============================================================================

func (p *Provider) ChatStream(ctx context.Context, req types.ChatRequest) (<-chan types.StreamEvent, error) {
	body, err := p.buildMessagesBody(req, true)
	if err != nil {
		return nil, err
	}

	p.mu.RLock()
	base := p.apiBase
	p.mu.RUnlock()
	httpReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/messages", body)
	sentKey, sentBearer := p.setHeaders(httpReq)

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("anthropic stream: %w", err)
	}

	// Same one-shot renewal as Chat: a 401 from an expired subscription token
	// is refreshed and replayed once; a second 401 is reported, not retried.
	if resp.StatusCode == http.StatusUnauthorized {
		if r2, err2, retried := p.retryAfter401(ctx, httpReq, sentKey, sentBearer); retried {
			resp.Body.Close()
			if err2 != nil {
				return nil, fmt.Errorf("anthropic stream after refresh: %w", err2)
			}
			resp = r2
		}
	}

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, p.statusError("anthropic stream", resp, errBody)
	}

	ch := make(chan types.StreamEvent, 64)
	go p.readSSEStream(resp.Body, ch)
	return ch, nil
}

// streamIdleTimeout is how long the SSE body may stay silent before we
// declare the connection dead (mirrors openai_compat; a package-level
// variable so tests can shrink it).
var streamIdleTimeout = 120 * time.Second

func (p *Provider) readSSEStream(body io.ReadCloser, ch chan types.StreamEvent) {
	defer close(ch)
	defer body.Close()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 128*1024), 1024*1024)

	// Idle watchdog: every received line resets it; when it fires the
	// stream has been silent past streamIdleTimeout, so emit a friendly
	// error and close the body to unblock the parked scanner. "done"
	// separates "reader gone" from "watchdog still pending" so the
	// watchdog can never block sending into an abandoned channel.
	done := make(chan struct{})
	defer close(done)
	var idleFired atomic.Bool
	watchdog := time.AfterFunc(streamIdleTimeout, func() {
		// The race this guards: readSSEStream can return (EOF / error /
		// message_stop) right as the timer expires, so close(done) and
		// close(ch) both run while this callback is starting. Stop() below
		// cannot recall a callback that is already running, and a select
		// between "send on closed ch" and "receive from closed done" flips
		// a coin — the losing flip is a fatal "panic: send on closed
		// channel" that kills the whole CLI (the "it quits by itself"
		// report). Recover turns the losing flip into a no-op: the stream
		// is over and nobody is listening anyway.
		defer func() { _ = recover() }()
		select {
		case ch <- types.StreamEvent{
			Type: types.EventError,
			Content: fmt.Sprintf("流式响应空闲超时（%s 内没有新数据），连接已断开。已生成内容见上方，可输入「继续」从断点接着生成。",
				streamIdleTimeout),
		}:
			idleFired.Store(true)
			body.Close()
		case <-done:
		}
	})
	// Disarm the timer when the stream ends. Without this the callback
	// stays armed for the full idle window after every reply and fires
	// into closed channels — surviving only via the recover above.
	defer watchdog.Stop()

	var (
		currentBlock   string // current text block being accumulated
		blockStreamed  bool   // currentBlock was already emitted via deltas
		toolName       string
		toolArgs       strings.Builder
		toolID         string
		currentToolIdx int = -1
		usage          *anthropicUsage
	)

	// handleBlockStop completes the current content block. It is idempotent:
	// after the first call every tracked state is zeroed, so the paired
	// "event: content_block_stop" + "data: {content_block_stop}" lines (or an
	// endpoint that emits only one of the two) never double-emit. Text that
	// was already streamed via text_delta is NOT re-emitted — the old code
	// resent the full block text at stop, so multi-block responses (text,
	// tool_use, text) persisted the second block twice.
	handleBlockStop := func() {
		if currentToolIdx >= 0 {
			// Tool use block finished — emit with complete args
			ch <- types.StreamEvent{
				Type: types.EventToolUse,
				ToolCall: &types.LiveToolCall{
					Index:     currentToolIdx,
					ID:        toolID,
					Name:      toolName,
					Arguments: toolArgs.String(),
				},
			}
			currentToolIdx = -1
			toolID = ""
			toolName = ""
			toolArgs.Reset()
		}
		if currentBlock != "" && !blockStreamed {
			// Compatibility: an endpoint that delivers the whole block up
			// front (no text_delta events) still gets its content emitted.
			ch <- types.StreamEvent{
				Type:    types.EventText,
				Content: currentBlock,
			}
		}
		currentBlock = ""
		blockStreamed = false
	}

	for scanner.Scan() {
		watchdog.Reset(streamIdleTimeout)
		line := scanner.Text()

		switch {
		case strings.HasPrefix(line, "event: "):
			eventType := strings.TrimPrefix(line, "event: ")

			switch eventType {
			case "content_block_start":
				// Next data line will have content block info
			case "content_block_delta":
				// Next data line has the delta
			case "content_block_stop":
				// Block complete. The companion data line carries the same
				// event; handleBlockStop is idempotent so both paths are safe.
				handleBlockStop()
			case "message_delta":
				// Message-level metadata
			case "message_stop":
				meta := types.StreamMeta{
					FinishReason: "end_turn",
					Model:        "claude",
				}
				if usage != nil {
					meta.Usage = types.TokenUsage{
						PromptTokens:     usage.InputTokens,
						CompletionTokens: usage.OutputTokens,
						TotalTokens:      usage.InputTokens + usage.OutputTokens,
						CacheHitTokens:   usage.CacheReadTokens,
						CacheWriteTokens: usage.CacheCreationTokens,
					}
				}
				ch <- types.StreamEvent{Type: types.EventDone, Meta: meta}
				return
			case "error":
				ch <- types.StreamEvent{Type: types.EventError, Content: "Anthropic stream error"}
				return
			}

		case strings.HasPrefix(line, "data: "):
			data := strings.TrimPrefix(line, "data: ")
			var event map[string]any
			if err := json.Unmarshal([]byte(data), &event); err != nil {
				continue
			}

			eventType, _ := event["type"].(string)

			switch eventType {
			case "content_block_start":
				// Only record the tool identity here. The provider emits a
				// single EventToolUse at content_block_stop with the complete
				// arguments — emitting at start too made every tool call run
				// twice in the engine (empty args first, then the real ones).
				if cb, ok := event["content_block"].(map[string]any); ok {
					cbType, _ := cb["type"].(string)
					if cbType == "tool_use" {
						currentToolIdx++
						if id, ok := cb["id"].(string); ok {
							toolID = id
						}
						if name, ok := cb["name"].(string); ok {
							toolName = name
						}
						toolArgs.Reset()
					}
				}

			case "content_block_delta":
				if delta, ok := event["delta"].(map[string]any); ok {
					deltaType, _ := delta["type"].(string)
					switch deltaType {
					case "text_delta":
						if text, ok := delta["text"].(string); ok && text != "" {
							currentBlock += text
							blockStreamed = true
							ch <- types.StreamEvent{
								Type:    types.EventText,
								Content: text,
							}
						}
					case "thinking_delta":
						// Extended-thinking blocks stream their reasoning via
						// thinking_delta; surface it as thinking so it is visible
						// instead of silently burning tokens. It is not part of
						// the assistant text content.
						if text, ok := delta["thinking"].(string); ok && text != "" {
							ch <- types.StreamEvent{
								Type:    types.EventThinking,
								Content: text,
							}
						}
					case "signature_delta":
						// The thinking block's cryptographic signature arrives as
						// its own delta. Forward it on EventThinking so the engine
						// can persist Message.ThinkingSignature — required to
						// replay thinking + tool_use turns back to the API.
						if sig, ok := delta["signature"].(string); ok && sig != "" {
							ch <- types.StreamEvent{
								Type:      types.EventThinking,
								Signature: sig,
							}
						}
					case "input_json_delta":
						if partial, ok := delta["partial_json"].(string); ok {
							toolArgs.WriteString(partial)
						}
					}
				}

			case "content_block_stop":
				// Endpoints that only send data lines (no "event: " lines) would
				// previously never close a block, so the next block's deltas were
				// appended to the previous block's text. Mirrors the event-line
				// path; idempotent.
				handleBlockStop()

			case "message_start":
				if msg, ok := event["message"].(map[string]any); ok {
					if u, ok := msg["usage"].(map[string]any); ok {
						usage = parseUsage(u)
					}
				}

			case "message_delta":
				if u, ok := event["usage"].(map[string]any); ok {
					if usage == nil {
						usage = &anthropicUsage{}
					}
					if v, ok := u["output_tokens"].(float64); ok {
						usage.OutputTokens = int(v)
					}
				}
			case "ping":
				// Keep-alive, ignore
			}
		}
	}

	// Scan loop ended without message_stop: EOF, a network error, or the
	// idle watchdog closing the body. ALWAYS surface scan errors — the old
	// code fell through silently, so a dropped connection ate whatever had
	// already streamed with no error event at all.
	if idleFired.Load() {
		return // watchdog already reported the friendly timeout error
	}
	if err := scanner.Err(); err != nil {
		ch <- types.StreamEvent{Type: types.EventError, Content: err.Error()}
		return
	}
	if usage == nil && currentBlock == "" && toolName == "" {
		ch <- types.StreamEvent{
			Type:    types.EventError,
			Content: "No response from Anthropic — please check your API key in Settings → Models",
		}
	}
}

func parseUsage(u map[string]any) *anthropicUsage {
	usage := &anthropicUsage{}
	if v, ok := u["input_tokens"].(float64); ok {
		usage.InputTokens = int(v)
	}
	if v, ok := u["output_tokens"].(float64); ok {
		usage.OutputTokens = int(v)
	}
	if v, ok := u["cache_read_input_tokens"].(float64); ok {
		usage.CacheReadTokens = int(v)
	}
	if v, ok := u["cache_creation_input_tokens"].(float64); ok {
		usage.CacheCreationTokens = int(v)
	}
	return usage
}

// ============================================================================
// Request building — Anthropic Messages format
// ============================================================================

func (p *Provider) buildMessagesBody(req types.ChatRequest, stream bool) (io.Reader, error) {
	// Anthropic accepts only user/assistant roles. Tool results travel as
	// tool_result blocks inside a user message, and engine-injected system
	// messages (LSP diagnostics, etc.) are folded into the top-level system
	// prompt. Consecutive same-role messages are merged: a batch of tool
	// results must be one user turn, not one user turn per result.
	var messages []map[string]any
	var systemExtra []string

	appendContent := func(role string, content any) {
		blocks := anthropicBlocks(content)
		if len(blocks) == 0 {
			return
		}
		if n := len(messages); n > 0 && messages[n-1]["role"] == role {
			prev := anthropicBlocks(messages[n-1]["content"])
			messages[n-1]["content"] = append(prev, blocks...)
			return
		}
		// Keep plain text as a string: existing callers (and the API) treat
		// string and single-text-block content identically, and preserving
		// the original shape keeps request diffs stable for prompt caching.
		if len(blocks) == 1 && blocks[0]["type"] == "text" {
			if s, ok := content.(string); ok {
				messages = append(messages, map[string]any{"role": role, "content": s})
				return
			}
		}
		messages = append(messages, map[string]any{"role": role, "content": blocks})
	}

	for _, msg := range req.Messages {
		switch {
		case msg.Role == types.RoleSystem:
			if msg.Content != "" {
				systemExtra = append(systemExtra, msg.Content)
			}
		case len(msg.ToolCalls) > 0:
			content := make([]map[string]any, 0, len(msg.ToolCalls)+2)
			// Replay the thinking block FIRST, verbatim with its signature:
			// Anthropic requires the original thinking block (signature
			// included) to precede tool_use blocks when replaying an
			// assistant turn — omitting it makes the follow-up request 400
			// ("expected `thinking` block" style errors).
			if msg.Thinking != "" {
				thinkingBlock := map[string]any{
					"type":     "thinking",
					"thinking": msg.Thinking,
				}
				if msg.ThinkingSignature != "" {
					thinkingBlock["signature"] = msg.ThinkingSignature
				}
				content = append(content, thinkingBlock)
			}
			for _, tc := range msg.ToolCalls {
				input := json.RawMessage(tc.Arguments)
				if len(bytes.TrimSpace(input)) == 0 {
					input = json.RawMessage("{}")
				}
				content = append(content, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": input,
				})
			}
			if msg.Content != "" {
				content = append(content, map[string]any{
					"type": "text",
					"text": msg.Content,
				})
			}
			appendContent("assistant", content)
		case msg.Role == types.RoleTool || msg.ToolID != "":
			appendContent("user", []map[string]any{
				{
					"type":        "tool_result",
					"tool_use_id": msg.ToolID,
					"content":     msg.Content,
				},
			})
		case msg.Role == types.RoleAssistant:
			// Plain assistant text may also carry thinking (a no-tool turn
			// from an extended-thinking model); replay it the same way.
			if msg.Thinking != "" {
				blocks := make([]map[string]any, 0, 2)
				thinkingBlock := map[string]any{
					"type":     "thinking",
					"thinking": msg.Thinking,
				}
				if msg.ThinkingSignature != "" {
					thinkingBlock["signature"] = msg.ThinkingSignature
				}
				blocks = append(blocks, thinkingBlock)
				if msg.Content != "" {
					blocks = append(blocks, map[string]any{
						"type": "text",
						"text": msg.Content,
					})
				}
				appendContent("assistant", blocks)
			} else {
				appendContent("assistant", anthropicContent(msg))
			}
		default:
			appendContent("user", anthropicContent(msg))
		}
	}

	// System prompt
	var systemContent []map[string]any
	if req.SystemPrompt != "" {
		systemContent = append(systemContent, map[string]any{
			"type": "text",
			"text": req.SystemPrompt,
		})
	}
	for _, extra := range systemExtra {
		systemContent = append(systemContent, map[string]any{
			"type": "text",
			"text": extra,
		})
	}

	body := map[string]any{
		"model":    req.Model,
		"messages": messages,
		"stream":   stream,
	}

	if len(systemContent) > 0 {
		body["system"] = systemContent

		// Cache breakpoint goes on the STABLE base prompt (block 0), never
		// the last block. Engine-injected system messages (LSP diagnostics,
		// compaction summaries) fold in as trailing system blocks and change
		// from request to request — marking the last block made the
		// breakpoint prefix itself change every round, so the multi-KB
		// system prompt + tool definitions never hit the prompt cache at
		// all. Anthropic caches by prefix up to each breakpoint; blocks
		// after the breakpoint simply stay out of the cache entry, which is
		// exactly where volatile injections belong.
		if p.SupportsCache() {
			if sc, ok := body["system"].([]map[string]any); ok && len(sc) > 0 {
				cc := map[string]string{"type": "ephemeral"}
				if req.CacheTTL != "" {
					cc["ttl"] = req.CacheTTL
				}
				sc[0]["cache_control"] = cc
			}
		}
	}

	if req.MaxTokens > 0 {
		body["max_tokens"] = req.MaxTokens
	} else {
		body["max_tokens"] = 8192
	}

	// nil = not configured (Anthropic's default stands). A pointer means a
	// value was deliberately chosen, and 0 is a valid one.
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.TopP > 0 {
		body["top_p"] = req.TopP
	}

	// Extended thinking (Claude Messages API "thinking" block). When enabled,
	// Anthropic requires temperature to stay at its default (1) and rejects
	// top_p / top_k overrides too — suppress all of them so the API never
	// rejects the call. budget_tokens
	// must be < max_tokens; clamp it to max_tokens/2 (>= 1024) as a safety net
	// so a misconfigured budget can never 400 the request.
	if req.Thinking != nil && req.Thinking.BudgetTokens > 0 {
		budget := req.Thinking.BudgetTokens
		maxTok := req.MaxTokens
		if maxTok <= 0 {
			maxTok = 8192
		}
		if budget >= maxTok {
			budget = maxTok / 2
		}
		if budget < 1024 {
			budget = 1024
		}
		body["thinking"] = map[string]any{
			"type":          "enabled",
			"budget_tokens": budget,
		}
		delete(body, "temperature")
		delete(body, "top_p")
	}

	// Tool definitions in Anthropic format
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{
				"name":         t.Name,
				"description":  t.Description,
				"input_schema": t.Parameters,
			})
		}
		body["tools"] = tools

		// Add cache_control to last tool for prompt caching
		if p.SupportsCache() && len(tools) > 0 {
			tools[len(tools)-1]["cache_control"] = map[string]string{"type": "ephemeral"}
		}
	}

	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}

	return bytes.NewReader(data), nil
}

// anthropicBlocks normalises anthropicContent's two return shapes (plain
// string or attachment blocks) into the block list the Messages API expects.
func anthropicBlocks(v any) []map[string]any {
	switch c := v.(type) {
	case string:
		if c == "" {
			return nil
		}
		return []map[string]any{{"type": "text", "text": c}}
	case []map[string]any:
		return c
	default:
		return nil
	}
}

// anthropicContent renders a message's content for the Anthropic Messages API.
// Image attachments on a normal message are emitted as image source blocks
// alongside the text; PDFs become native `document` blocks (Anthropic reads
// text and page images itself). Messages without attachments stay plain text
// so existing conversations are unaffected.
func anthropicContent(msg types.Message) any {
	if len(msg.Attachments) == 0 {
		return msg.Content
	}
	var blocks []map[string]any
	if msg.Content != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": msg.Content})
	}
	for _, att := range msg.Attachments {
		switch {
		case att.Type == "image" && att.Data != "":
			mt := att.MIMEType
			if mt == "" {
				mt = "image/png"
			}
			blocks = append(blocks, map[string]any{
				"type": "image",
				"source": map[string]any{
					"type":       "base64",
					"media_type": mt,
					"data":       att.Data,
				},
			})
		case att.IsPDF() && att.Data != "":
			blocks = append(blocks, map[string]any{
				"type": "document",
				"source": map[string]any{
					"type":       "base64",
					"media_type": "application/pdf",
					"data":       att.Data,
				},
			})
		}
	}
	if len(blocks) > 0 {
		return blocks
	}
	return msg.Content
}

// setHeaders applies auth for the credential kind currently held and returns
// what it actually sent, so the 401 path can tell whether the failed request
// raced against a credential change made by a concurrent one.
func (p *Provider) setHeaders(req *http.Request) (string, bool) {
	p.mu.RLock()
	k, bearer := p.apiKey, p.bearer
	p.mu.RUnlock()
	req.Header.Set("Content-Type", "application/json")
	if bearer {
		// Subscription tokens only work as Bearer; a stale x-api-key (e.g.
		// left on a retried request) must not ride along.
		req.Header.Set("Authorization", "Bearer "+k)
		req.Header.Del("x-api-key")
	} else {
		req.Header.Set("x-api-key", k)
		req.Header.Del("Authorization")
	}
	req.Header.Set("anthropic-version", AnthropicVersion)
	req.Header.Set("User-Agent", "iCode/0.1.0")
	return k, bearer
}

// tryRefreshOn401 runs the one-shot renewal for a request that came back 401.
// It returns true only when the credential actually changed, so an API-key
// user (whose refresher hands back the same key) never sees a retry.
// Concurrent requests converge here; the auth-side per-provider lock keeps the
// vendor round-trip to one.
func (p *Provider) tryRefreshOn401(ctx context.Context, sentKey string, sentBearer bool) bool {
	p.mu.RLock()
	fn := p.refreshFn
	p.mu.RUnlock()
	if fn == nil {
		return false
	}
	tok, bearer, err := fn(ctx, sentKey)
	if err != nil || tok == "" || (tok == sentKey && bearer == sentBearer) {
		return false
	}
	p.mu.Lock()
	p.apiKey = tok
	p.bearer = bearer
	p.mu.Unlock()
	return true
}

// retryAfter401 refreshes the credential once and re-sends the request. The
// third return is false when no retry was attempted, meaning the caller must
// surface the original response's error.
func (p *Provider) retryAfter401(ctx context.Context, req *http.Request, sentKey string, sentBearer bool) (*http.Response, error, bool) {
	if req.GetBody == nil {
		return nil, nil, false
	}
	if !p.tryRefreshOn401(ctx, sentKey, sentBearer) {
		return nil, nil, false
	}
	nb, err := req.GetBody()
	if err != nil {
		return nil, nil, false
	}
	retryReq, err := http.NewRequestWithContext(ctx, req.Method, req.URL.String(), nb)
	if err != nil {
		return nil, nil, false
	}
	p.setHeaders(retryReq)
	resp, err := p.httpClient.Do(retryReq)
	if err != nil {
		return nil, err, true
	}
	return resp, nil, true
}

// ============================================================================
// Response parsing
// ============================================================================

func (p *Provider) parseMessagesResponse(body io.Reader) (*types.Message, error) {
	var resp messagesResponse
	if err := json.NewDecoder(body).Decode(&resp); err != nil {
		return nil, fmt.Errorf("decode anthropic response: %w", err)
	}

	msg := &types.Message{
		Role:      types.RoleAssistant,
		Timestamp: time.Now(),
		Metadata: types.MessageMeta{
			Model:        resp.Model,
			FinishReason: resp.StopReason,
		},
	}

	for _, block := range resp.Content {
		switch block.Type {
		case "text":
			msg.Content += block.Text
		case "thinking":
			// Extended thinking: keep alongside the message so follow-up
			// requests can replay it (required for thinking + tool_use turns)
			// and the UI can show the reasoning separately.
			msg.Thinking += block.Thinking
			if block.Signature != "" {
				msg.ThinkingSignature = block.Signature
			}
		case "tool_use":
			argsJSON, _ := json.Marshal(block.Input)
			msg.ToolCalls = append(msg.ToolCalls, types.ToolCall{
				ID:        block.ID,
				Name:      block.Name,
				Arguments: string(argsJSON),
			})
		}
	}

	if resp.Usage.InputTokens > 0 {
		msg.Metadata.TokenCount = resp.Usage.InputTokens + resp.Usage.OutputTokens
	}

	return msg, nil
}

// ============================================================================
// Wire types
// ============================================================================

type messagesResponse struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Role       string         `json:"role"`
	Model      string         `json:"model"`
	Content    []contentBlock `json:"content"`
	StopReason string         `json:"stop_reason"`
	Usage      anthropicUsage `json:"usage"`
}

type contentBlock struct {
	Type  string         `json:"type"`
	Text  string         `json:"text,omitempty"`
	ID    string         `json:"id,omitempty"`
	Name  string         `json:"name,omitempty"`
	Input map[string]any `json:"input,omitempty"`
	// Thinking + Signature carry the extended-thinking block. When replaying
	// an assistant turn that contains tool_use, Anthropic requires the
	// original thinking block (with its cryptographic signature) to be sent
	// back verbatim — omitting it makes the API reject the follow-up request.
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
}

type anthropicUsage struct {
	InputTokens         int `json:"input_tokens"`
	OutputTokens        int `json:"output_tokens"`
	CacheReadTokens     int `json:"cache_read_input_tokens"`
	CacheCreationTokens int `json:"cache_creation_input_tokens"`
}

// ============================================================================
// Default models
// ============================================================================

func DefaultModels() []types.ModelInfo {
	return []types.ModelInfo{
		{
			ID:              "claude-fable-5",
			Name:            "Claude Fable 5",
			Description:     "Anthropic 最强模型，为长时运行 agent 提供下一代智能（2026-06 GA，1M 上下文）",
			Provider:        ProviderName,
			ContextWindow:   1000000,
			MaxOutputTokens: 128000,
			Plans: []types.TokenPlan{
				{
					Name:        "coding-plan",
					Description: "Standard coding plan with prompt caching",
					InputPrice:  10.0,
					OutputPrice: 50.0,
					CachePrice:  1.0,
				},
			},
			Capabilities: types.ModelCap{
				Tools:     true,
				Streaming: true,
				JSONMode:  false,
			},
			SupportsVision: true,
			UpdatedAt:      time.Now(),
		},
		{
			ID:              "claude-opus-5",
			Name:            "Claude Opus 5",
			Description:     "复杂 agentic 编码与企业级工作负载的首选（1M 上下文）",
			Provider:        ProviderName,
			ContextWindow:   1000000,
			MaxOutputTokens: 128000,
			Plans: []types.TokenPlan{
				{
					Name:        "coding-plan",
					Description: "Standard coding plan with prompt caching",
					InputPrice:  5.0,
					OutputPrice: 25.0,
					CachePrice:  0.5,
				},
			},
			Capabilities: types.ModelCap{
				Tools:     true,
				Streaming: true,
				JSONMode:  false,
			},
			SupportsVision: true,
			UpdatedAt:      time.Now(),
		},
		{
			ID:              "claude-sonnet-5",
			Name:            "Claude Sonnet 5",
			Description:     "速度与智能的最佳平衡，日常编码主力（1M 上下文，训练截止 2026-01）",
			Provider:        ProviderName,
			ContextWindow:   1000000,
			MaxOutputTokens: 128000,
			Plans: []types.TokenPlan{
				{
					Name:        "coding-plan",
					Description: "Standard coding plan with prompt caching",
					InputPrice:  3.0,
					OutputPrice: 15.0,
					CachePrice:  0.3,
				},
			},
			Capabilities: types.ModelCap{
				Tools:     true,
				Streaming: true,
				JSONMode:  false,
			},
			SupportsVision: true,
			UpdatedAt:      time.Now(),
		},
		{
			ID:              "claude-haiku-4-5-20251001",
			Name:            "Claude Haiku 4.5",
			Description:     "最快、近前沿智能，成本最优（200k 上下文，训练截止 2025-02）",
			Provider:        ProviderName,
			ContextWindow:   200000,
			MaxOutputTokens: 64000,
			Plans: []types.TokenPlan{
				{
					Name:        "token-plan",
					Description: "Cost-optimized plan",
					InputPrice:  1.0,
					OutputPrice: 5.0,
					CachePrice:  0.1,
				},
			},
			Capabilities: types.ModelCap{
				Tools:     true,
				Streaming: true,
			},
			SupportsVision: true,
			UpdatedAt:      time.Now(),
		},
	}
}
