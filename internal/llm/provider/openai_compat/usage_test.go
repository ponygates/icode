package openai_compat

import (
	"encoding/json"
	"testing"

	"github.com/ponygates/icode/internal/types"
)

// TestUsageInfoTokenUsageDeepSeek: DeepSeek includes cache hits inside
// prompt_tokens and reports hit/miss explicitly. The uncached portion must
// come from prompt_cache_miss_tokens (exact), not prompt_tokens minus hit.
func TestUsageInfoTokenUsageDeepSeek(t *testing.T) {
	raw := `{
		"prompt_tokens": 1000,
		"completion_tokens": 100,
		"total_tokens": 1100,
		"prompt_cache_hit_tokens": 800,
		"prompt_cache_miss_tokens": 200
	}`
	var u usageInfo
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := u.tokenUsage()
	want := types.TokenUsage{
		PromptTokens:     200,
		CompletionTokens: 100,
		TotalTokens:      1100,
		CacheHitTokens:   800,
	}
	if got != want {
		t.Fatalf("DeepSeek: got %+v, want %+v", got, want)
	}
}

// TestUsageInfoTokenUsageOpenAI: OpenAI/OpenRouter report cached_tokens
// (hits included in prompt_tokens, no explicit miss field). PromptTokens
// must be normalized to prompt_tokens - cached_tokens.
func TestUsageInfoTokenUsageOpenAI(t *testing.T) {
	raw := `{
		"prompt_tokens": 1000,
		"completion_tokens": 100,
		"total_tokens": 1100,
		"cached_tokens": 700
	}`
	var u usageInfo
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := u.tokenUsage()
	want := types.TokenUsage{
		PromptTokens:     300,
		CompletionTokens: 100,
		TotalTokens:      1100,
		CacheHitTokens:   700,
	}
	if got != want {
		t.Fatalf("OpenAI: got %+v, want %+v", got, want)
	}
}

// TestUsageInfoTokenUsageAnthropicCompat: Anthropic's OpenAI-compatible
// surface EXCLUDES cache tokens from prompt_tokens and reports
// cache_creation/cache_read separately. PromptTokens must stay as-is and
// write/hit must map through.
func TestUsageInfoTokenUsageAnthropicCompat(t *testing.T) {
	raw := `{
		"prompt_tokens": 300,
		"completion_tokens": 100,
		"total_tokens": 1200,
		"cache_creation_input_tokens": 500,
		"cache_read_input_tokens": 300
	}`
	var u usageInfo
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := u.tokenUsage()
	want := types.TokenUsage{
		PromptTokens:     300,
		CompletionTokens: 100,
		TotalTokens:      1200,
		CacheHitTokens:   300,
		CacheWriteTokens: 500,
	}
	if got != want {
		t.Fatalf("Anthropic-compat: got %+v, want %+v", got, want)
	}
}

// TestUsageInfoTokenUsageNoCache: zero-cache responses pass through
// untouched — the common no-prefix-hit path must not distort numbers.
func TestUsageInfoTokenUsageNoCache(t *testing.T) {
	u := usageInfo{PromptTokens: 500, CompletionTokens: 50, TotalTokens: 550}
	got := u.tokenUsage()
	if got.PromptTokens != 500 || got.CacheHitTokens != 0 || got.CacheWriteTokens != 0 {
		t.Fatalf("no-cache passthrough distorted: %+v", got)
	}
}
