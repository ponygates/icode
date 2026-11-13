package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ponygates/icode/internal/types"
)

func TestNewProvider(t *testing.T) {
	p := New("sk-ant-test", "")
	if p.Name() != ProviderName {
		t.Errorf("expected name %q, got %q", ProviderName, p.Name())
	}
	if p.apiBase != DefaultBase {
		t.Errorf("expected base %q, got %q", DefaultBase, p.apiBase)
	}
	if p.apiKey != "sk-ant-test" {
		t.Errorf("expected api key %q, got %q", "sk-ant-test", p.apiKey)
	}
}

func TestNewProvider_CustomBase(t *testing.T) {
	customBase := "https://custom.anthropic.com"
	p := New("sk-test", customBase)
	if p.apiBase != customBase {
		t.Errorf("expected custom base %q, got %q", customBase, p.apiBase)
	}
}

func TestName(t *testing.T) {
	p := New("sk-test", "")
	if p.Name() != "anthropic" {
		t.Errorf("expected 'anthropic', got %q", p.Name())
	}
}

func TestListModels(t *testing.T) {
	p := New("sk-test", "")
	models := p.ListModels()
	if len(models) == 0 {
		t.Fatal("expected at least 1 model")
	}

	// Check for the known model IDs
	modelIDs := make(map[string]bool)
	for _, m := range models {
		modelIDs[m.ID] = true
		if m.ContextWindow <= 0 {
			t.Errorf("model %q: context window should be > 0", m.ID)
		}
		if len(m.Plans) == 0 {
			t.Errorf("model %q: expected at least 1 pricing plan", m.ID)
		}
		if m.Provider != ProviderName {
			t.Errorf("model %q: expected provider %q, got %q", m.ID, ProviderName, m.Provider)
		}
	}

	if !modelIDs["claude-fable-5"] {
		t.Error("expected claude-fable-5 in model list")
	}
	if !modelIDs["claude-opus-5"] {
		t.Error("expected claude-opus-5 in model list")
	}
	if !modelIDs["claude-sonnet-5"] {
		t.Error("expected claude-sonnet-5 in model list")
	}
	if !modelIDs["claude-haiku-4-5-20251001"] {
		t.Error("expected claude-haiku-4-5-20251001 in model list")
	}
}

func TestAllModelsHaveValidConfig(t *testing.T) {
	p := New("sk-test", "")
	for _, m := range p.ListModels() {
		if m.ContextWindow <= 0 {
			t.Errorf("model %q: context window should be > 0", m.ID)
		}
		if m.MaxOutputTokens <= 0 {
			t.Errorf("model %q: max output tokens should be > 0", m.ID)
		}
		if m.Provider != ProviderName {
			t.Errorf("model %q: provider should be %q", m.ID, ProviderName)
		}
	}
}

func TestSupportsCache(t *testing.T) {
	p := New("sk-test", "")
	if !p.SupportsCache() {
		t.Error("Anthropic should support cache")
	}
}

func TestSetCredentials(t *testing.T) {
	p := New("old-key", "https://old.example.com")

	p.SetCredentials("new-key", "")
	if p.apiKey != "new-key" {
		t.Errorf("expected apiKey 'new-key', got %q", p.apiKey)
	}
	if p.apiBase != "https://old.example.com" {
		t.Errorf("apiBase should not have changed")
	}

	p.SetCredentials("", "https://new.example.com")
	if p.apiBase != "https://new.example.com" {
		t.Errorf("expected apiBase 'https://new.example.com', got %q", p.apiBase)
	}
}

func TestSetTimeout(t *testing.T) {
	p := New("sk-test", "")

	p.SetTimeout(30)
	if p.httpClient.Timeout != 30*time.Second {
		t.Errorf("expected timeout 30s, got %v", p.httpClient.Timeout)
	}

	// Zero should reset to 120s
	p.SetTimeout(0)
	if p.httpClient.Timeout != 120*time.Second {
		t.Errorf("expected timeout reset to 120s, got %v", p.httpClient.Timeout)
	}
}

func TestChatStream_WithMockServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check auth header
		auth := r.Header.Get("x-api-key")
		if auth != "sk-ant-test" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"invalid api key"}`))
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude-sonnet-5","stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello from"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" Claude"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`))
	}))
	defer server.Close()

	p := New("sk-ant-test", server.URL)
	ch, err := p.ChatStream(context.Background(), types.ChatRequest{
		Model: "claude-sonnet-5",
		Messages: []types.Message{
			{Role: types.RoleUser, Content: "test"},
		},
	})
	if err != nil {
		t.Fatalf("ChatStream failed: %v", err)
	}

	var events []types.StreamEvent
	for e := range ch {
		events = append(events, e)
	}

	if len(events) < 2 {
		t.Fatalf("expected at least 2 events, got %d", len(events))
	}

	// Check text content
	foundText := false
	foundDone := false
	var fullText string
	for _, e := range events {
		if e.Type == types.EventText {
			foundText = true
			fullText += e.Content
		}
		if e.Type == types.EventDone {
			foundDone = true
		}
	}

	if !foundText {
		t.Error("expected text events")
	} else if fullText != "Hello from Claude" {
		t.Errorf("expected 'Hello from Claude', got %q", fullText)
	}

	if !foundDone {
		t.Error("expected done event")
	}
}

func TestChatStream_HTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"invalid api key"}`))
	}))
	defer server.Close()

	p := New("bad-key", server.URL)
	_, err := p.ChatStream(context.Background(), types.ChatRequest{
		Model: "claude-sonnet-5",
		Messages: []types.Message{
			{Role: types.RoleUser, Content: "hi"},
		},
	})
	if err == nil {
		t.Fatal("expected error for HTTP 401, got nil")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("error should mention HTTP status, got: %v", err)
	}
}

func TestChatStream_ToolCall(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude-sonnet-5","stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"read_file","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\": \"main.go\"}"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":15}}

event: message_stop
data: {"type":"message_stop"}

`))
	}))
	defer server.Close()

	p := New("sk-test", server.URL)
	ch, err := p.ChatStream(context.Background(), types.ChatRequest{
		Model: "claude-sonnet-5",
		Messages: []types.Message{
			{Role: types.RoleUser, Content: "read file"},
		},
	})
	if err != nil {
		t.Fatalf("ChatStream failed: %v", err)
	}

	// Exactly one event per tool call, emitted at content_block_stop with the
	// fully accumulated arguments. Emitting at content_block_start too made
	// the engine execute every tool twice (empty args first).
	seenTool := make(map[int]*types.LiveToolCall)
	toolEvents := 0
	foundDone := false
	for e := range ch {
		if e.Type == types.EventToolUse && e.ToolCall != nil {
			toolEvents++
			seenTool[e.ToolCall.Index] = e.ToolCall
		}
		if e.Type == types.EventDone {
			foundDone = true
		}
	}

	if toolEvents != 1 {
		t.Fatalf("expected exactly 1 tool use event, got %d", toolEvents)
	}
	if len(seenTool) == 0 {
		t.Fatal("expected at least 1 tool use event")
	}

	tc, ok := seenTool[0]
	if !ok {
		t.Fatal("expected tool call at index 0")
	}
	if tc.Name != "read_file" {
		t.Errorf("expected tool 'read_file', got %q", tc.Name)
	}
	if !strings.Contains(tc.Arguments, "main.go") {
		t.Errorf("expected arguments containing main.go, got %q", tc.Arguments)
	}
	if tc.ID != "toolu_1" {
		t.Errorf("expected tool ID 'toolu_1', got %q", tc.ID)
	}

	if !foundDone {
		t.Error("expected done event")
	}
}

// decodeBody unmarshals a buildMessagesBody reader for assertion.
func decodeBody(t *testing.T, body io.Reader) map[string]any {
	t.Helper()
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	return m
}

// Tool results must be user messages carrying tool_result blocks — Anthropic
// rejects role "tool" — and consecutive results must collapse into ONE user
// turn. Engine-injected system messages belong in the top-level system prompt.
func TestBuildMessagesBody_ToolResultsUseUserRole(t *testing.T) {
	p := New("sk-test", "")
	body, err := p.buildMessagesBody(types.ChatRequest{
		Model:        "claude-sonnet-5",
		SystemPrompt: "base prompt",
		Messages: []types.Message{
			{Role: types.RoleUser, Content: "read it"},
			{Role: types.RoleAssistant, Content: "calling", ToolCalls: []types.ToolCall{
				{ID: "toolu_1", Name: "read_file", Arguments: `{"path":"a"}`},
			}},
			{Role: types.RoleTool, ToolID: "toolu_1", Content: "first"},
			{Role: types.RoleTool, ToolID: "toolu_2", Content: "second"},
			{Role: types.RoleSystem, Content: "diagnostics"},
		},
	}, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	m := decodeBody(t, body)

	msgs, ok := m["messages"].([]any)
	if !ok {
		t.Fatalf("messages type = %T", m["messages"])
	}
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages (user, assistant, merged tool results), got %d: %v", len(msgs), msgs)
	}
	wantRoles := []string{"user", "assistant", "user"}
	for i, want := range wantRoles {
		got := msgs[i].(map[string]any)["role"]
		if got != want {
			t.Fatalf("messages[%d].role = %v, want %q", i, got, want)
		}
	}

	assistantBlocks := msgs[1].(map[string]any)["content"].([]any)
	if len(assistantBlocks) != 2 {
		t.Fatalf("assistant blocks = %d, want text + tool_use", len(assistantBlocks))
	}
	toolUse := assistantBlocks[0].(map[string]any)
	if toolUse["type"] != "tool_use" || toolUse["id"] != "toolu_1" {
		t.Fatalf("unexpected tool_use block: %v", toolUse)
	}
	if _, ok := toolUse["input"].(map[string]any); !ok {
		t.Fatalf("tool_use input must decode as an object, got %T", toolUse["input"])
	}

	toolBlocks := msgs[2].(map[string]any)["content"].([]any)
	if len(toolBlocks) != 2 {
		t.Fatalf("expected 2 merged tool_result blocks, got %d", len(toolBlocks))
	}
	if toolBlocks[0].(map[string]any)["type"] != "tool_result" {
		t.Fatalf("first block = %v, want tool_result", toolBlocks[0])
	}

	system, ok := m["system"].([]any)
	if !ok || len(system) != 2 {
		t.Fatalf("system blocks = %v, want base prompt + diagnostics", m["system"])
	}
	if system[1].(map[string]any)["text"] != "diagnostics" {
		t.Fatalf("system[1] = %v", system[1])
	}
}

func TestBuildMessagesBody_Thinking(t *testing.T) {
	p := New("sk-test", "")
	body, err := p.buildMessagesBody(types.ChatRequest{
		Model:       "claude-sonnet-5",
		Messages:    []types.Message{{Role: types.RoleUser, Content: "hi"}},
		MaxTokens:   8192,
		Temperature: types.Temp(0.7),
		Thinking:    &types.ThinkingConfig{BudgetTokens: 4096},
	}, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	m := decodeBody(t, body)
	th, ok := m["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("thinking block missing: %v", m["thinking"])
	}
	if th["type"] != "enabled" {
		t.Fatalf("thinking type = %v, want enabled", th["type"])
	}
	if th["budget_tokens"] != float64(4096) {
		t.Fatalf("budget_tokens = %v, want 4096", th["budget_tokens"])
	}
	// Extended thinking requires temperature=1 (default): any configured
	// temperature must be suppressed or the API rejects the call.
	if _, has := m["temperature"]; has {
		t.Fatalf("temperature must be suppressed when thinking is enabled")
	}
}

func TestBuildMessagesBody_ThinkingClampsBudget(t *testing.T) {
	p := New("sk-test", "")
	// budget == max_tokens would 400 the request → clamped to max_tokens/2.
	body, err := p.buildMessagesBody(types.ChatRequest{
		Model:     "claude-sonnet-5",
		Messages:  []types.Message{{Role: types.RoleUser, Content: "hi"}},
		MaxTokens: 4000,
		Thinking:  &types.ThinkingConfig{BudgetTokens: 4000},
	}, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	m := decodeBody(t, body)
	th := m["thinking"].(map[string]any)
	if th["budget_tokens"] != float64(2000) {
		t.Fatalf("budget should clamp to max_tokens/2, got %v", th["budget_tokens"])
	}
}

func TestBuildMessagesBody_NoThinkingPreservesTemperature(t *testing.T) {
	p := New("sk-test", "")
	body, err := p.buildMessagesBody(types.ChatRequest{
		Model:       "claude-sonnet-5",
		Messages:    []types.Message{{Role: types.RoleUser, Content: "hi"}},
		Temperature: types.Temp(0.5),
	}, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	m := decodeBody(t, body)
	if _, has := m["thinking"]; has {
		t.Fatalf("thinking must be absent when not configured")
	}
	if m["temperature"] != float64(0.5) {
		t.Fatalf("temperature should be preserved without thinking, got %v", m["temperature"])
	}
}

// A per-model override of 0 means "deterministic" and must reach the API. The
// old float64 + `> 0` guard dropped it silently, so choosing 0 in the settings
// dialog produced the provider default instead.
func TestBuildMessagesBody_ExplicitZeroTemperatureIsSent(t *testing.T) {
	p := New("sk-test", "")
	body, err := p.buildMessagesBody(types.ChatRequest{
		Model:       "claude-sonnet-5",
		Messages:    []types.Message{{Role: types.RoleUser, Content: "hi"}},
		Temperature: types.Temp(0),
	}, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	m := decodeBody(t, body)
	if m["temperature"] != float64(0) {
		t.Fatalf("explicit 0 temperature must be sent, got %v (present=%v)",
			m["temperature"], m["temperature"] != nil)
	}
}

// top_p is forwarded, and suppressed alongside temperature when extended
// thinking is on (Anthropic rejects both in that mode).
func TestBuildMessagesBody_TopPForwardedAndSuppressedWithThinking(t *testing.T) {
	p := New("sk-test", "")

	body, err := p.buildMessagesBody(types.ChatRequest{
		Model:    "claude-sonnet-5",
		Messages: []types.Message{{Role: types.RoleUser, Content: "hi"}},
		TopP:     0.4,
	}, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if m := decodeBody(t, body); m["top_p"] != float64(0.4) {
		t.Fatalf("top_p = %v, want 0.4", m["top_p"])
	}

	body, err = p.buildMessagesBody(types.ChatRequest{
		Model:       "claude-sonnet-5",
		Messages:    []types.Message{{Role: types.RoleUser, Content: "hi"}},
		Temperature: types.Temp(0.9),
		TopP:        0.4,
		Thinking:    &types.ThinkingConfig{BudgetTokens: 2048},
	}, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	m := decodeBody(t, body)
	if _, has := m["top_p"]; has {
		t.Fatalf("top_p must be suppressed when thinking is enabled")
	}
	if _, has := m["temperature"]; has {
		t.Fatalf("temperature must be suppressed when thinking is enabled")
	}
}

// stallingBody emits one Anthropic SSE event pair, then parks until Close —
// a provider that stalls mid-stream with no EOF and no RST.
type stallingBody struct {
	once   sync.Once
	closed chan struct{}
}

func (b *stallingBody) Read(p []byte) (int, error) {
	event := "event: content_block_delta\n" +
		"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"
	return copy(p, event), nil
}

func (b *stallingBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

// blockingAnthropicBody yields one event pair on the first Read and parks on
// further Reads until Close releases it (what a stalled connection looks
// like to the scanner).
type blockingAnthropicBody struct {
	first bool
	park  *stallingBody
}

func (b *blockingAnthropicBody) Read(p []byte) (int, error) {
	if b.first {
		b.first = false
		event := "event: content_block_delta\n" +
			"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"
		return copy(p, event), nil
	}
	<-b.park.closed
	return 0, io.EOF
}

func (b *blockingAnthropicBody) Close() error { return b.park.Close() }

// TestReadSSEStream_IdleWatchdog: a stalled SSE stream gets a friendly
// idle-timeout EventError and the channel closes without a duplicate raw
// scan error.
func TestReadSSEStream_IdleWatchdog(t *testing.T) {
	old := streamIdleTimeout
	streamIdleTimeout = 150 * time.Millisecond
	defer func() { streamIdleTimeout = old }()

	p := New("sk-test", "")
	ch := make(chan types.StreamEvent, 64)
	body := &blockingAnthropicBody{first: true, park: &stallingBody{closed: make(chan struct{})}}
	go p.readSSEStream(body, ch)

	// First event: the streamed "hi" text.
	select {
	case ev := <-ch:
		if ev.Type != types.EventText || ev.Content != "hi" {
			t.Fatalf("first event = %+v, want text 'hi'", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no first event")
	}
	// Then the watchdog fires with the friendly idle-timeout error.
	select {
	case ev := <-ch:
		if ev.Type != types.EventError || !strings.Contains(ev.Content, "空闲超时") {
			t.Fatalf("second event = %+v, want idle-timeout EventError", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watchdog never fired")
	}
	// And the channel closes (no duplicate raw error from the broken scan).
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("expected channel closed after idle error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("channel never closed")
	}
}

// eofAnthropicBody ends the SSE stream immediately: the scanner sees EOF,
// readSSEStream returns (and closes done + ch) long before the idle
// watchdog expires.
type eofAnthropicBody struct{}

func (eofAnthropicBody) Read(p []byte) (int, error) { return 0, io.EOF }
func (eofAnthropicBody) Close() error               { return nil }

// TestReadSSEStream_WatchdogFiresAfterStreamEndsWithoutPanic guards the
// "panic: send on closed channel" race: the stream ends right around the
// moment the idle watchdog expires, so the callback runs against the
// closed ch/done channels. Before the recover guard in the callback this
// crashed the whole CLI ~50% of the runs (the "it quits by itself" report);
// without watchdog.Stop() the armed timer even outlived every reply.
func TestReadSSEStream_WatchdogFiresAfterStreamEndsWithoutPanic(t *testing.T) {
	old := streamIdleTimeout
	streamIdleTimeout = 80 * time.Millisecond
	defer func() { streamIdleTimeout = old }()

	p := New("sk-test", "")
	ch := make(chan types.StreamEvent, 64)
	go p.readSSEStream(eofAnthropicBody{}, ch)

	// Drain: the EOF body ends readSSEStream almost immediately, and ~80ms
	// later the armed watchdog fires into the closed channels. Without the
	// recover guard the losing coin flip here is a fatal panic in this
	// very test process.
	for range ch {
	}
	time.Sleep(300 * time.Millisecond) // let the watchdog callback run
}

// TestChat_TimeoutModel asserts the streaming-safe timeout model: no
// whole-request client timeout; the 120s bounds the first response instead.
func TestChat_TimeoutModel(t *testing.T) {
	p := New("sk-test", "")
	if p.httpClient.Timeout != 0 {
		t.Errorf("client whole-request timeout = %v, want 0 (streaming-safe)", p.httpClient.Timeout)
	}
	tr, ok := p.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T, want *http.Transport", p.httpClient.Transport)
	}
	if tr.ResponseHeaderTimeout != 120*time.Second {
		t.Errorf("ResponseHeaderTimeout = %v, want 120s", tr.ResponseHeaderTimeout)
	}
	if p.timeout != 120*time.Second {
		t.Errorf("provider timeout field = %v, want 120s", p.timeout)
	}
}

// Anthropic reads PDFs natively, so a PDF attachment must become a document
// block (base64) rather than being dropped or sent as an image.
func TestBuildMessagesBody_PDFDocumentBlock(t *testing.T) {
	p := New("sk-test", "")
	body, err := p.buildMessagesBody(types.ChatRequest{
		Model: "claude-sonnet-5",
		Messages: []types.Message{{
			Role:    types.RoleUser,
			Content: "summarise",
			Attachments: []types.Attachment{
				{Type: "pdf", MIMEType: "application/pdf", Data: "JVBERi0=", Name: "contract.pdf"},
			},
		}},
		MaxTokens: 1024,
	}, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	m := decodeBody(t, body)
	msgs, _ := m["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("want 1 message, got %d", len(msgs))
	}
	first, _ := msgs[0].(map[string]any)
	blocks, ok := first["content"].([]any)
	if !ok {
		t.Fatalf("content should be block array, got %T", first["content"])
	}
	var doc map[string]any
	for _, b := range blocks {
		if bm, ok := b.(map[string]any); ok && bm["type"] == "document" {
			doc = bm
		}
	}
	if doc == nil {
		t.Fatalf("no document block emitted: %v", blocks)
	}
	src, _ := doc["source"].(map[string]any)
	if src["type"] != "base64" || src["media_type"] != "application/pdf" || src["data"] != "JVBERi0=" {
		t.Fatalf("unexpected document source: %v", src)
	}
}

// The cache breakpoint must sit on the STABLE base prompt (system block 0),
// never the last block. Engine-injected system messages (LSP diagnostics,
// compaction summaries) change every round; marking the last block made the
// breakpoint prefix drift on every request, so the multi-KB system prompt +
// tools never hit the prompt cache at all.
func TestBuildMessagesBody_CacheBreakpointOnStablePrefix(t *testing.T) {
	p := New("sk-test", "")
	body, err := p.buildMessagesBody(types.ChatRequest{
		Model:        "claude-sonnet-5",
		SystemPrompt: "stable base prompt",
		CacheTTL:     "1h",
		Messages: []types.Message{
			{Role: types.RoleUser, Content: "hi"},
			// Engine injections: LSP diagnostics + compaction summary —
			// both volatile, both fold in AFTER the base prompt.
			{Role: types.RoleSystem, Content: "LSP diagnostics (changes every round)"},
			{Role: types.RoleSystem, Content: "## Previous Conversation Summary\nchanged by rolling merge"},
		},
		Tools: []types.ToolDef{{
			Name:        "read_file",
			Description: "read",
			Parameters:  map[string]any{"type": "object"},
		}},
		MaxTokens: 1024,
	}, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	m := decodeBody(t, body)

	system, ok := m["system"].([]any)
	if !ok || len(system) != 3 {
		t.Fatalf("system blocks = %v, want base + diagnostics + summary", m["system"])
	}

	// Breakpoint on block 0 (the stable base prompt), carrying the TTL.
	base := system[0].(map[string]any)
	cc, ok := base["cache_control"].(map[string]any)
	if !ok {
		t.Fatalf("system[0] must carry the cache breakpoint: %v", base)
	}
	if cc["type"] != "ephemeral" || cc["ttl"] != "1h" {
		t.Fatalf("cache_control = %v, want ephemeral + 1h ttl", cc)
	}

	// Volatile injections sit AFTER the breakpoint and must not carry one —
	// a second breakpoint on a changing block would re-introduce the drift.
	for i := 1; i < len(system); i++ {
		if blk, ok := system[i].(map[string]any); ok {
			if _, has := blk["cache_control"]; has {
				t.Fatalf("system[%d] must not carry cache_control (volatile injection after the breakpoint): %v", i, blk)
			}
		}
	}

	// Tools breakpoint stays on the last tool, before the system prefix.
	tools, ok := m["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %v", m["tools"])
	}
	lastTool := tools[len(tools)-1].(map[string]any)
	if tcc, ok := lastTool["cache_control"].(map[string]any); !ok || tcc["type"] != "ephemeral" {
		t.Fatalf("last tool must keep its cache breakpoint: %v", lastTool)
	}
}

// Without engine injections the breakpoint still lands on block 0, so the
// plain single-block system prompt keeps caching.
func TestBuildMessagesBody_CacheBreakpointWithoutInjections(t *testing.T) {
	p := New("sk-test", "")
	body, err := p.buildMessagesBody(types.ChatRequest{
		Model:        "claude-sonnet-5",
		SystemPrompt: "stable base prompt",
		Messages:     []types.Message{{Role: types.RoleUser, Content: "hi"}},
		MaxTokens:    1024,
	}, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	m := decodeBody(t, body)
	system, ok := m["system"].([]any)
	if !ok || len(system) != 1 {
		t.Fatalf("system blocks = %v, want exactly the base prompt", m["system"])
	}
	base := system[0].(map[string]any)
	if cc, ok := base["cache_control"].(map[string]any); !ok || cc["type"] != "ephemeral" {
		t.Fatalf("single-block system prompt must carry the breakpoint: %v", base)
	}
}
