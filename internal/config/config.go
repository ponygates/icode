// Package config manages iCode runtime configuration from files, environment, and CLI flags.
package config

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/ponygates/icode/internal/secure"
)

// SecurityLevel controls how data is handled when sent to external services.
// Higher levels = more restrictive. This addresses Claude Code's opaque
// telemetry problem — iCode NEVER sends data externally without the user
// knowing exactly what level is active.
type SecurityLevel string

const (
	SecLocal        SecurityLevel = "local"        // 本地处理: no API calls at all, pure local
	SecDesensitize  SecurityLevel = "desensitize"  // 脱敏处理: sanitize PII before sending
	SecLocalLLM     SecurityLevel = "local-llm"    // 本地大模型: local models only (Ollama etc)
	SecForeignLLM   SecurityLevel = "foreign-llm"  // 国外大模型: international API providers allowed
	SecUnrestricted SecurityLevel = "unrestricted" // 无限制: all providers, no restrictions
)

func ParseSecurityLevel(s string) SecurityLevel {
	switch s {
	case "local":
		return SecLocal
	case "desensitize":
		return SecDesensitize
	case "local-llm":
		return SecLocalLLM
	case "foreign-llm":
		return SecForeignLLM
	case "unrestricted":
		return SecUnrestricted
	default:
		return SecLocal // safest default
	}
}

// NetworkCfg bounds model-initiated web access (the fetch tool).
//
// These lists apply to fetch only. Provider endpoints, OAuth and MCP transports
// are user-configured and keep working regardless, so an allowlist cannot
// silently break a working setup.
type NetworkCfg struct {
	// AllowedDomains, when non-empty, is the complete set of hosts the model
	// may fetch. Entries match the host and its subdomains.
	AllowedDomains []string `yaml:"allowed_domains,omitempty" json:"allowed_domains,omitempty"`
	// DeniedDomains always wins over AllowedDomains.
	DeniedDomains []string `yaml:"denied_domains,omitempty" json:"denied_domains,omitempty"`
}

// BrowserCfg configures the interactive browser tool.
type BrowserCfg struct {
	// AllowPrivateHosts permits loopback and private-range targets. Off by
	// default because the model drives this tool, and a developer machine's
	// loopback is where local admin panels live. Turn it on to drive a dev
	// server at localhost:3000. Cloud metadata addresses stay blocked either
	// way.
	AllowPrivateHosts bool `yaml:"allow_private_hosts,omitempty" json:"allow_private_hosts,omitempty"`
}

// AuditCfg controls the local action log written to ~/.icode/audit.
//
// The log holds metadata only (tool, path, decision, duration, sandbox), never
// arguments or output, so it can stay enabled by default without exporting the
// user's code.
type AuditCfg struct {
	// Enabled is nil when unset, which means enabled.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Dir overrides the output directory (absolute path). Empty means
	// ~/.icode/audit.
	Dir string `yaml:"dir,omitempty" json:"dir,omitempty"`
}

// boolPtr returns a pointer to b (handy for optional bool config fields whose
// zero value is meaningful).
func boolPtr(b bool) *bool { return &b }

// Config is the root configuration object.
type Config struct {
	mu sync.RWMutex

	Language      string                 `yaml:"language" json:"language"`
	SecurityLevel SecurityLevel          `yaml:"security_level" json:"security_level"`
	Providers     map[string]ProviderCfg `yaml:"providers" json:"providers"`
	Models        []ModelCfg             `yaml:"models" json:"models"`
	Defaults      DefaultCfg             `yaml:"defaults" json:"defaults"`
	TUI           TUICfg                 `yaml:"tui" json:"tui"`
	Tools         ToolsCfg               `yaml:"tools" json:"tools"`
	Permission    PermissionCfg          `yaml:"permission" json:"permission"`
	Sandbox       SandboxCfg             `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`
	Audit         AuditCfg               `yaml:"audit,omitempty" json:"audit,omitempty"`
	Network       NetworkCfg             `yaml:"network,omitempty" json:"network,omitempty"`
	Browser       BrowserCfg             `yaml:"browser,omitempty" json:"browser,omitempty"`
	Server        ServerCfg              `yaml:"server" json:"server"`
	Scheduler     SchedulerCfg           `yaml:"scheduler" json:"scheduler"`
	Update        UpdateCfg              `yaml:"update" json:"update"`
	LSP           LSPCfg                 `yaml:"lsp" json:"lsp"`
	// Knowledge configures the local document knowledge base (RAG).
	Knowledge KnowledgeCfg `yaml:"knowledge" json:"knowledge"`
	// Notify configures system-level desktop notifications.
	Notify NotifyCfg `yaml:"notify" json:"notify"`
	// HistoryPersist controls whether typed prompts are saved to
	// ~/.icode/input_history.json so ↑ can recall them across sessions.
	// Local-only (0600), never uploaded. Default: true; set false to opt out.
	HistoryPersist *bool          `yaml:"history_persist,omitempty" json:"history_persist,omitempty"`
	MCP            []MCPServerCfg `yaml:"mcp" json:"mcp"`
	// MCPImportWorkBuddy controls whether MCP servers configured in
	// WorkBuddy's ~/.workbuddy/mcp.json are auto-imported at startup
	// (explicit iCode entries always win on name conflicts). Default: true.
	MCPImportWorkBuddy *bool `yaml:"mcp_import_workbuddy,omitempty" json:"mcp_import_workbuddy,omitempty"`
	// Routing configures the "auto" model router.
	Routing RoutingCfg `yaml:"routing" json:"routing"`
	// Multimodal configures the image/video generation backend used by the
	// image_gen and video_gen tools.
	Multimodal MultimodalCfg `yaml:"multimodal" json:"multimodal"`
	// Voice configures the speech-to-text (ASR) provider for the /voice feature.
	Voice VoiceCfg `yaml:"voice" json:"voice"`
	// Hooks maps lifecycle event names (PreToolUse/PostToolUse/
	// UserPromptSubmit/Stop) to hook rules — external commands fired during
	// the agent loop.
	Hooks map[string][]HookRule `yaml:"hooks" json:"hooks"`
	// EnableProjectHooks opts into lifecycle hooks defined in project-tier
	// config files (.icoderc.yaml / .icode/config.yaml / icode.yaml …).
	// Project-level hooks are IGNORED by default: hooks execute arbitrary
	// shell commands and a PreToolUse hook can override the permission gate
	// (permissionDecision:"allow"), so a cloned repository must not be able
	// to arm them just by shipping a config file. Set this in the USER
	// config (~/.icode/config.yaml) — a project file cannot trust itself,
	// the flag is snapshotted before any project file loads.
	EnableProjectHooks bool `yaml:"enable_project_hooks,omitempty" json:"enable_project_hooks,omitempty"`
	// Autostart, when true, registers iCode to launch in desktop mode on OS
	// login (Windows: HKCU Run key; macOS: LaunchAgent; Linux: autostart
	// desktop file). Default false — iCode never auto-starts without an
	// explicit opt-in from the user.
	Autostart bool `yaml:"autostart,omitempty" json:"autostart,omitempty"`
	// Proxy is an optional HTTP(S) proxy URL (e.g. http://127.0.0.1:7890)
	// applied to all model/provider traffic. Empty means the standard
	// HTTP_PROXY / HTTPS_PROXY environment variables are honoured instead.
	// It is applied to the process environment at server start and on each
	// settings save, so it takes effect without a restart.
	Proxy string `yaml:"proxy,omitempty" json:"proxy,omitempty"`
	// Budget caps estimated model spend in USD (same face-value accounting as
	// /cost; see docs for the CNY/USD caveat). 0 = unlimited. Enforced per
	// session and per UTC day; 80% warns once, 100% blocks new rounds.
	Budget BudgetCfg `yaml:"budget,omitempty" json:"budget,omitempty"`
	// Logging configures local structured JSON logs. Default: info level,
	// ~/.icode/logs/icode.log, 10 MiB × 3 backups. "off" disables file logging.
	// There is deliberately no network/telemetry handler.
	Logging LoggingCfg `yaml:"logging,omitempty" json:"logging,omitempty"`

	// layers records which settings layer contributed each last write, and
	// rawLayers keeps the managed layer so it can be re-applied after any
	// lower-priority source (CLI flags) mutates the config at runtime.
	// Neither is persisted — they are runtime bookkeeping only.
	layers    map[string]string         `yaml:"-" json:"-"`
	rawLayers map[string]map[string]any `yaml:"-" json:"-"`
}

// HookRule mirrors hooks.Rule but lives here so config stays dependency-free.
type HookRule struct {
	Matcher string `yaml:"matcher" json:"matcher"`
	Command string `yaml:"command" json:"command"`
	Timeout int    `yaml:"timeout" json:"timeout"`
	// OnFailure controls what a hook FAILURE (non-zero exit other than 2,
	// timeout, spawn error) does: "block" makes any failure block the
	// action. Empty keeps the legacy contract (only exit code 2 blocks).
	OnFailure string `yaml:"onFailure,omitempty" json:"onFailure,omitempty"`
}

// MCPServerCfg describes a single Model Context Protocol server connection.
// It mirrors mcp.ServerConfig so the desktop settings UI can fully manage it.
type MCPServerCfg struct {
	Name    string            `yaml:"name" json:"name"`
	Type    string            `yaml:"type" json:"type"` // stdio | sse | http (http = Streamable HTTP)
	Command string            `yaml:"command,omitempty" json:"command,omitempty"`
	Args    []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env     []string          `yaml:"env,omitempty" json:"env,omitempty"`
	URL     string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	// HeadersEnc holds the DPAPI-encrypted form of Headers (which may carry
	// Authorization bearer tokens) for disk persistence. Only ciphertext
	// reaches the disk; the plaintext map stays in memory at runtime.
	HeadersEnc string `yaml:"headers_enc,omitempty" json:"-"`
	Enabled    bool   `yaml:"enabled" json:"enabled"`
	TrustMode  string `yaml:"trust_mode,omitempty" json:"trust_mode,omitempty"` // ask | readonly | all
}

// DefaultCfg holds the user's preferred model / provider / permission mode,
// persisted by the settings interface and applied on chat startup.
type DefaultCfg struct {
	Model          string   `yaml:"model" json:"model"`
	Provider       string   `yaml:"provider" json:"provider"`
	Mode           string   `yaml:"mode" json:"mode"`
	Temperature    float64  `yaml:"temperature" json:"temperature"`
	MaxTokens      int      `yaml:"max_tokens" json:"max_tokens"`
	Cache          bool     `yaml:"cache" json:"cache"`
	SystemPrompt   string   `yaml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
	FallbackModels []string `yaml:"fallback_models,omitempty" json:"fallback_models,omitempty"`
	// OutputStyle controls answer verbosity injected into the system prompt:
	// concise | normal | verbose (empty = normal).
	OutputStyle string `yaml:"output_style,omitempty" json:"output_style,omitempty"`
	// ThinkingTokens enables Anthropic extended thinking when > 0 (budget in
	// tokens, e.g. 4096). 0 = disabled. Only affects Anthropic-capable models.
	ThinkingTokens int `yaml:"thinking_tokens,omitempty" json:"thinking_tokens,omitempty"`
	// PromptCacheTTL overrides the ephemeral cache breakpoint TTL for the main
	// conversation (Anthropic cache_control ttl, e.g. "1h"). Subagent TTL stays
	// separate via SubagentPromptCacheTTL (Claude Code promptCacheTtl parity).
	PromptCacheTTL         string `yaml:"prompt_cache_ttl,omitempty" json:"prompt_cache_ttl,omitempty"`
	SubagentPromptCacheTTL string `yaml:"subagent_prompt_cache_ttl,omitempty" json:"subagent_prompt_cache_ttl,omitempty"`
	// ExtraDirs are additional working directories (beyond cwd) the agent may
	// reference, surfaced in the system prompt (Claude Code /add-dir parity).
	ExtraDirs []string `yaml:"extra_dirs,omitempty" json:"extra_dirs,omitempty"`
	// WorkingDir is the directory /cd persists so subsequent launches of the
	// CLI/TUI/server start there instead of the process launch directory.
	WorkingDir string `yaml:"working_dir,omitempty" json:"working_dir,omitempty"`
	// Smart model routing: cheap model for simple queries, powerful for complex
	CheapModel    string `yaml:"cheap_model,omitempty" json:"cheap_model,omitempty"`
	CheapProv     string `yaml:"cheap_provider,omitempty" json:"cheap_provider,omitempty"`
	PowerfulModel string `yaml:"powerful_model,omitempty" json:"powerful_model,omitempty"`
	PowerfulProv  string `yaml:"powerful_provider,omitempty" json:"powerful_provider,omitempty"`
	// ModelPricing overrides list-price cost figures per model so /cost and
	// the status line reflect contracted rates instead of catalog prices
	// (Claude Code modelPricing parity). Key = model ID.
	ModelPricing map[string]PricingOverride `yaml:"model_pricing,omitempty" json:"model_pricing,omitempty"`
}

// PricingOverride is a per-model contracted price (CNY per million tokens).
// Any zero field falls back to the model's built-in plan price.
type PricingOverride struct {
	InputPrice  float64 `yaml:"input" json:"input"`
	OutputPrice float64 `yaml:"output" json:"output"`
	CachePrice  float64 `yaml:"cache,omitempty" json:"cache,omitempty"`
}

// BudgetCfg caps estimated model spend in pricing-table units. Values <= 0
// mean unlimited. The historical *_usd keys are retained for config
// compatibility; mixed CNY/USD plans are summed at face value, not FX-rate.
type BudgetCfg struct {
	// DailyUSD caps total estimated spend across all sessions per UTC day.
	DailyUSD float64 `yaml:"daily_usd,omitempty" json:"daily_usd,omitempty"`
	// SessionUSD caps estimated spend over a session's entire lifetime,
	// including activity before a restart or resume.
	SessionUSD float64 `yaml:"session_usd,omitempty" json:"session_usd,omitempty"`
}

// LoggingCfg configures local structured logs. No setting enables network
// reporting: the only sink is a local rolling file (or io.Discard when off).
type LoggingCfg struct {
	// Level: debug | info | warn | error | off (empty = info).
	Level string `yaml:"level,omitempty" json:"level,omitempty"`
	// File overrides ~/.icode/logs/icode.log. Relative paths resolve from cwd.
	File string `yaml:"file,omitempty" json:"file,omitempty"`
	// MaxSizeMB rotates before a record would exceed this size (0 = 10).
	MaxSizeMB int `yaml:"max_size_mb,omitempty" json:"max_size_mb,omitempty"`
	// MaxBackups is the number of rotated .1..N files kept (0 = 3).
	MaxBackups int `yaml:"max_backups,omitempty" json:"max_backups,omitempty"`
}

type ProviderCfg struct {
	APIKey string `yaml:"api_key,omitempty" json:"-"`
	// APIKeyEnc holds the DPAPI-encrypted form of APIKey for disk persistence.
	// It is the only key representation written to disk; APIKey stays in memory.
	APIKeyEnc string `yaml:"api_key_enc,omitempty" json:"-"`
	APIBase   string `yaml:"api_base" json:"api_base,omitempty"`
	Timeout   int    `yaml:"timeout_sec" json:"timeout_sec,omitempty"`
	Disabled  bool   `yaml:"disabled" json:"disabled,omitempty"`
	// EnabledModels restricts this vendor to a chosen subset of its models,
	// using the vendor's own model ids (e.g. "deepseek-v4-flash"). The desktop
	// settings UI writes it after a live "fetch models" pass, so a user can
	// keep only the models their key actually serves.
	//
	// Empty means "no restriction": the full built-in catalogue stays
	// available. That keeps configs written before this feature, and vendors
	// the user never curated, working exactly as before.
	EnabledModels []string `yaml:"enabled_models,omitempty" json:"enabled_models,omitempty"`
	// OAuth configures a subscription-account (OAuth 2.0 authorization-code +
	// PKCE) login for this vendor. It carries no secrets; the tokens a
	// successful login yields are stored in APIKey (access) and Grant (refresh).
	// Endpoints are deliberately NOT shipped as built-in defaults: the official
	// Anthropic/OpenAI documentation does not publish them (the Claude Code auth
	// docs describe only the browser flow and where credentials land, and the
	// modern flow is RFC 8414 discovery + RFC 7591 DCR), so they must be filled
	// in from the vendor's own authorization-server metadata.
	OAuth *OAuthCfg `yaml:"oauth,omitempty" json:"oauth,omitempty"`
	// Grant records that this vendor was logged in with a subscription account
	// and holds the refresh credential. nil means "API key only".
	Grant *OAuthGrant `yaml:"grant,omitempty" json:"grant,omitempty"`
}

// OAuthCfg is the static, non-secret configuration of a provider's OAuth flow.
type OAuthCfg struct {
	// AuthorizeURL is where the browser is sent to grant access.
	AuthorizeURL string `yaml:"authorize_url,omitempty" json:"authorize_url,omitempty"`
	// TokenURL is the RFC 6749 token endpoint (authorization-code exchange and
	// refresh_token grant both POST here).
	TokenURL string `yaml:"token_url,omitempty" json:"token_url,omitempty"`
	// RegisterURL is an RFC 7591 dynamic-client-registration endpoint, used only
	// when UsesDCR is set and ClientID is empty.
	RegisterURL string `yaml:"register_url,omitempty" json:"register_url,omitempty"`
	// DiscoveryURL is an RFC 8414 authorization-server metadata document. When
	// set and AuthorizeURL/TokenURL are blank, they are read from it.
	DiscoveryURL string `yaml:"discovery_url,omitempty" json:"discovery_url,omitempty"`
	// ClientID is a published client id. Empty with UsesDCR triggers a
	// registration request; empty without DCR is a configuration error. It is
	// left unset here because vendors ship different ids and iCode does not
	// guess.
	ClientID string `yaml:"client_id,omitempty" json:"client_id,omitempty"`
	// Scopes to request. Empty uses whatever the discovery document declares.
	Scopes []string `yaml:"scopes,omitempty" json:"scopes,omitempty"`
	// RedirectBase is the loopback origin iCode listens on for the callback
	// (e.g. "http://127.0.0.1"). The port is chosen when the listener binds.
	RedirectBase string `yaml:"redirect_base,omitempty" json:"redirect_base,omitempty"`
	// UsesDCR marks vendors that require dynamic client registration instead of
	// a shipped client_id (Anthropic's documented modern flow).
	UsesDCR bool `yaml:"uses_dcr,omitempty" json:"uses_dcr,omitempty"`
}

// OAuthGrant holds the persisted result of a subscription login. The access
// token lives in ProviderCfg.APIKey (so any Bearer provider uses it unchanged);
// only the refresh token is an extra secret and is encrypted at rest like the
// API key.
type OAuthGrant struct {
	RefreshToken    string `yaml:"refresh_token,omitempty" json:"-"`
	RefreshTokenEnc string `yaml:"refresh_token_enc,omitempty" json:"-"`
	// ExpiresAt is the access-token expiry as Unix seconds; 0 means "no expiry
	// reported", in which case no proactive refresh happens.
	ExpiresAt int64 `yaml:"expires_at,omitempty" json:"expires_at,omitempty"`
	// Account is the human identity the vendor returned (email/sub), shown by
	// status as the signed-in subscription.
	Account string `yaml:"account,omitempty" json:"account,omitempty"`
}

// Subscription returns the grant's expiry and account for status display, or
// ok=false when the provider has no OAuth grant (API-key-only).
func (p ProviderCfg) Subscription() (expiresAt time.Time, account string, ok bool) {
	if p.Grant == nil || strings.TrimSpace(p.APIKey) == "" {
		return time.Time{}, "", false
	}
	if p.Grant.ExpiresAt > 0 {
		expiresAt = time.Unix(p.Grant.ExpiresAt, 0)
	}
	return expiresAt, p.Grant.Account, true
}

// VendorModelID strips a leading "provider/" from a model id when present, so
// callers can compare against vendor-native ids regardless of which convention
// a provider's catalogue happens to use (deepseek stores bare ids, ollama
// stores them prefixed).
func VendorModelID(provider, modelID string) string {
	if provider != "" && strings.HasPrefix(modelID, provider+"/") {
		return modelID[len(provider)+1:]
	}
	return modelID
}

// IsModelEnabled reports whether a model passes its provider's EnabledModels
// filter. An absent provider or an empty filter means everything is enabled.
func (c *Config) IsModelEnabled(provider, modelID string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	pc, ok := c.Providers[provider]
	if !ok || len(pc.EnabledModels) == 0 {
		return true
	}
	vendorID := VendorModelID(provider, modelID)
	for _, id := range pc.EnabledModels {
		if id == modelID || id == vendorID {
			return true
		}
	}
	return false
}

// SetEnabledModels records the chosen subset for a provider. Passing an empty
// slice clears the restriction (back to the full catalogue).
func (c *Config) SetEnabledModels(provider string, modelIDs []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Providers == nil {
		c.Providers = map[string]ProviderCfg{}
	}
	pc := c.Providers[provider]
	pc.EnabledModels = modelIDs
	c.Providers[provider] = pc
}

// ModelCfg describes a (possibly user-defined) model entry. Built-in models
// come from the provider registry; users can add custom models or override the
// display name of a built-in one. `ID` is the stable key "provider/model_id".
type ModelCfg struct {
	ID            string `yaml:"id" json:"id"` // stable key: provider/model_id
	Provider      string `yaml:"provider" json:"provider"`
	ModelID       string `yaml:"model_id" json:"model_id"`
	Name          string `yaml:"name" json:"name"` // editable display name
	BaseURL       string `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	ContextWindow int    `yaml:"context_window,omitempty" json:"context_window,omitempty"`
	MaxOutput     int    `yaml:"max_output_tokens,omitempty" json:"max_output_tokens,omitempty"`
	// Temperature / TopP are optional per-model generation overrides. They are
	// pointers so "unset" is distinguishable from an explicit 0 — a user who
	// wants fully deterministic sampling sets temperature 0, which is a valid
	// value and must not be mistaken for "no override".
	Temperature *float64 `yaml:"temperature,omitempty" json:"temperature,omitempty"`
	TopP        *float64 `yaml:"top_p,omitempty" json:"top_p,omitempty"`
	FreeTier    bool     `yaml:"free_tier,omitempty" json:"free_tier,omitempty"`
	Custom      bool     `yaml:"custom,omitempty" json:"custom,omitempty"` // true for user-added models
}

// ModelKey builds the stable model key "provider/model_id".
func ModelKey(provider, modelID string) string {
	return provider + "/" + modelID
}

type TUICfg struct {
	Theme    string `yaml:"theme" json:"theme"`
	SyntaxHL bool   `yaml:"syntax_highlight" json:"syntax_highlight"`
	DiffMode string `yaml:"diff_mode" json:"diff_mode"`
	// Vim toggles vi-style key bindings in the CLI TUI (mirrors Claude Code's
	// /vim). Off by default.
	Vim bool `yaml:"vim" json:"vim"`
	// Zen folds all tool-output cards in the CLI TUI (OpenCode Zen parity).
	Zen bool `yaml:"zen" json:"zen"`
	// ShowStatusLine controls the bottom status bar. Defaults to true; a nil
	// pointer means "unset" → treated as true by consumers.
	ShowStatusLine *bool `yaml:"show_status_line,omitempty" json:"show_status_line,omitempty"`
	// Bell controls the task-completion bell: when a generation runs longer
	// than ~30s the CLI emits BEL (\x07) so the terminal (Windows Terminal /
	// iTerm2 / etc.) flashes its tab or raises a system notification — the
	// user can background the window without missing the finish. Defaults to
	// true; nil means "unset" → treated as true.
	Bell *bool `yaml:"bell,omitempty" json:"bell,omitempty"`
	// Mouse controls SGR mouse tracking in the CLI TUI (the /mouse toggle).
	// Off = the terminal regains native click-drag text selection; Shift+drag
	// always selects regardless. Defaults to true; nil means "unset" → true.
	Mouse *bool `yaml:"mouse,omitempty" json:"mouse,omitempty"`
}

type ToolsCfg struct {
	BashTimeout int `yaml:"bash_timeout_sec" json:"bash_timeout_sec"`
	// MaxToolRounds caps agent tool iterations per turn (0 = default 25).
	MaxToolRounds int `yaml:"max_tool_rounds" json:"max_tool_rounds"`
	// AutoCompactPct is the auto-compact threshold as a percent of the active
	// model's ContextWindow — when the estimated context reaches it, the
	// engine compacts older turns automatically (Claude Code / Codex parity).
	// nil = default 85; 0 = disable (manual /compact only).
	AutoCompactPct *int `yaml:"auto_compact_pct,omitempty" json:"auto_compact_pct,omitempty"`
	// BudgetGlobalChars caps total tool-output characters per turn
	// (tokenopt Level 4 budget enforcer; 0 = default 200000).
	BudgetGlobalChars int      `yaml:"budget_global_chars" json:"budget_global_chars"`
	AllowedPaths      []string `yaml:"allowed_paths" json:"allowed_paths"`
	DeniedCommands    []string `yaml:"denied_commands" json:"denied_commands"`
}

// SandboxCfg configures operating-system level confinement for model-issued
// shell commands. It is deliberately separate from PermissionCfg: the gate
// decides whether a command may run at all, the sandbox decides what the
// process can reach once it does. One can be strict while the other is loose.
type SandboxCfg struct {
	// Mode is auto | on | off. auto enables confinement when the platform
	// supports it and warns before falling back; on refuses to run shell
	// commands without a backend; off disables confinement explicitly.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`

	// WritablePaths lists extra directories the confined process may write to.
	// The working directory is granted separately (see GrantWorkspace); the
	// child also gets a private temp directory of its own. Toolchain caches
	// (GOPATH, GOCACHE, npm cache) usually belong here.
	WritablePaths []string `yaml:"writable_paths,omitempty" json:"writable_paths,omitempty"`

	// Network is deny | allow. deny is the default; allow grants the platform's
	// client capability wholesale, since per-host rules are not expressible.
	Network string `yaml:"network,omitempty" json:"network,omitempty"`

	// GrantWorkspace permits the backend to add an inheritable access-control
	// entry for the working directory. Without it a confined process cannot
	// even use the project directory as its cwd, so it defaults to true — but
	// the user is always told when an ACE is written. Set false to opt out and
	// supply writable_paths instead.
	GrantWorkspace *bool `yaml:"grant_workspace,omitempty" json:"grant_workspace,omitempty"`

	// ConfineUserShell extends confinement to commands the user types with the
	// "!" prefix in the TUI. It defaults to false on purpose: those commands
	// are typed at the keyboard by the person who already owns the shell, and
	// confining them breaks ordinary work — `git push` needs the network, an
	// editor launch needs access well outside the project. The model-issued
	// commands this sandbox exists for are unaffected by this setting.
	//
	// Setting it true puts "!" under exactly the same boundary as a model
	// command, which is useful when the terminal output is being pasted in
	// from elsewhere.
	ConfineUserShell *bool `yaml:"confine_user_shell,omitempty" json:"confine_user_shell,omitempty"`
}

// PermissionCfg tunes the permission gate's escalation behaviour.
type PermissionCfg struct {
	// StrikeThreshold is the number of consecutive ask/deny decisions after
	// which a session is forced back into manual mode (every action must be
	// confirmed). 0 disables the escalation. Default 3.
	StrikeThreshold int `yaml:"strike_threshold" json:"strike_threshold"`

	// HumanizeLLMPolish routes denial reasons through the session model for a
	// friendlier rewrite. Default false — denials stay deterministic local
	// templates (no extra network call, no content leaves the machine).
	HumanizeLLMPolish bool `yaml:"humanize_llm_polish" json:"humanize_llm_polish"`

	// Rules are parameter-level permission rules evaluated BEFORE any mode
	// logic, following Claude Code's Tool(payload) pattern syntax:
	//
	//	[[permission.rules]]
	//	pattern  = "Bash(git push:*)"
	//	decision = "ask"     # always confirm, even in auto/yolo
	//
	//	[[permission.rules]]
	//	pattern  = "Edit(**.md)"
	//	decision = "allow"
	//
	// Decisions: "allow" | "deny" | "ask". First match wins; a matched rule
	// overrides every other path (mode defaults, tool rules, session allows)
	// so destructive patterns can be hard-blocked regardless of exceptions.
	Rules []PermRule `yaml:"rules" json:"rules"`

	// ClassifierModel enables the auto-mode classifier (Claude Code parity):
	// a cheap model (format "provider/model", e.g. "deepseek/deepseek-chat")
	// that evaluates Write/Execute/Connect tool calls in auto mode and
	// auto-approves the safe ones, so the user is only interrupted for
	// genuinely risky operations. Empty = rule-based auto (mutating ops ask).
	ClassifierModel string `yaml:"classifier_model" json:"classifier_model"`
}

// PermRule is one parameter-level permission rule (pattern + outcome).
type PermRule struct {
	Pattern  string `yaml:"pattern" json:"pattern"`
	Decision string `yaml:"decision" json:"decision"`
}

type ServerCfg struct {
	Enabled bool   `yaml:"enabled" json:"enabled"`
	Port    int    `yaml:"port" json:"port"`
	Host    string `yaml:"host" json:"host"`

	// MeshListen is the dedicated cross-machine listener for peer message
	// intake, e.g. "0.0.0.0:8788". Empty (default) = mesh inbound disabled
	// and the main API stays loopback-only. The endpoint is token-gated
	// (X-Mesh-Token), so exposure is limited to authenticated peers.
	MeshListen string `yaml:"mesh_listen" json:"mesh_listen"`

	// RemoteListen is the optional remote-control listener (WorkBuddy Claw /
	// ZCode Remote Control parity), e.g. "0.0.0.0:8789". When set, a
	// phone-friendly /remote page plus /api/remote/* endpoints are served,
	// gated by the same Bearer apiToken — so a phone on the LAN can watch
	// status and send prompts while the main API stays loopback-only.
	RemoteListen string `yaml:"remote_listen" json:"remote_listen"`
}

// SchedulerCfg configures the automation scheduler, including the off-peak
// window used by "idle" tasks (智谱 Idle Tasks parity).
type SchedulerCfg struct {
	// IdleStart / IdleEnd define the off-peak window ("HH:MM", 24h) in which
	// "idle" tasks run. IdleStart > IdleEnd wraps midnight. Default 00:00–06:00.
	IdleStart string `yaml:"idle_start" json:"idle_start"`
	IdleEnd   string `yaml:"idle_end" json:"idle_end"`
}

type UpdateCfg struct {
	AutoUpdate bool   `yaml:"auto_update" json:"auto_update"`
	Channel    string `yaml:"channel" json:"channel"`
	IntervalH  int    `yaml:"interval_hours" json:"interval_hours"`
}

// LSPCfg controls language-server-backed code intelligence (diagnostics
// injected after tool execution). When Enabled, the engine lazily starts the
// matching language server (gopls/pyright/...) on first file edit.
type LSPCfg struct {
	Enabled   bool     `yaml:"enabled" json:"enabled"`
	AutoStart []string `yaml:"auto_start" json:"auto_start"` // language IDs to start eagerly (e.g. ["go","python"])
}

// KnowledgeCfg configures the local document knowledge base (RAG).
type KnowledgeCfg struct {
	// Dirs lists directories to index for /kb search and search_knowledge.
	Dirs []string `yaml:"dirs" json:"dirs"`
	// TopK is the number of passages returned per search. Default 5.
	TopK int `yaml:"top_k" json:"top_k"`
}

// NotifyCfg controls system-level desktop notifications (toast/balloon).
type NotifyCfg struct {
	// Enabled turns system notifications on/off. Default true.
	Enabled bool `yaml:"enabled" json:"enabled"`
	// QuietFrom / QuietTo define a daily do-not-disturb window in "HH:MM"
	// (24h). When both are set, notifications are suppressed inside the
	// window. A window that wraps midnight is expressed as from > to.
	QuietFrom string `yaml:"quiet_from" json:"quiet_from"`
	QuietTo   string `yaml:"quiet_to" json:"quiet_to"`
}

// RoutingCfg configures the "auto" model router.
//   - Mode "embedding" (DEFAULT): local, offline, zero-token semantic classifier
//     (nearest-centroid cosine over hashed features) that refines the
//     keyword baseline only when confident — smarter routing without spending
//     any tokens on classification. An empty mode also maps to embedding.
//   - Mode "keyword": zero-cost keyword/length heuristic only (legacy/fallback).
//   - Mode "llm": grade complexity with a cheap LLM call (3s budget,
//     falls back to keyword heuristic on error/timeout).
type RoutingCfg struct {
	Mode            string `yaml:"mode" json:"mode"`                                             // keyword | embedding | llm (default: embedding)
	ClassifierModel string `yaml:"classifier_model,omitempty" json:"classifier_model,omitempty"` // model for llm mode; defaults to cheap model
}

// MultimodalCfg configures the backend for the image_gen / video_gen tools.
// The default backend speaks the OpenAI-compatible images API, which most
// providers (OpenAI, Zhipu, volcengine, and WorkBuddy's multimodal gateway)
// expose. When unset the tools return a friendly "not configured" hint rather
// than an error, so the model can gracefully explain the missing setup.
type MultimodalCfg struct {
	// ImageBaseURL is the OpenAI-compatible images endpoint base
	// (e.g. https://api.openai.com/v1). The tool POSTs to {base}/images/generations.
	ImageBaseURL string `yaml:"image_base_url,omitempty" json:"image_base_url,omitempty"`
	// ImageModel is the image model id (e.g. "dall-e-3", "cogview-3").
	ImageModel string `yaml:"image_model,omitempty" json:"image_model,omitempty"`
	// VideoBaseURL is the video generation endpoint base. The tool POSTs to
	// {base}/videos/generations and, when the response is async, polls the
	// returned task id.
	VideoBaseURL string `yaml:"video_base_url,omitempty" json:"video_base_url,omitempty"`
	// VideoModel is the video model id (e.g. "cogvideox", "sora").
	VideoModel string `yaml:"video_model,omitempty" json:"video_model,omitempty"`
	// APIKey authenticates both endpoints (Bearer). Falls back to the
	// ICODE_MULTIMODAL_API_KEY / OPENAI_API_KEY environment variables.
	APIKey string `yaml:"api_key,omitempty" json:"-"`
	// APIKeyEnc holds the DPAPI-encrypted form of APIKey for disk persistence.
	APIKeyEnc string `yaml:"api_key_enc,omitempty" json:"-"`
	// OutputDir is where generated media is saved. Defaults to ./.icode/generated.
	OutputDir string `yaml:"output_dir,omitempty" json:"output_dir,omitempty"`
}

// VoiceCfg configures the speech-to-text (ASR) provider for the /voice feature.
type VoiceCfg struct {
	// Provider selects the ASR backend: "zhipu" (default), "baidu", or "xfyun".
	Provider string `yaml:"provider,omitempty" json:"provider,omitempty"`
	// Baidu-specific credentials (required when provider=baidu). The JSON tags
	// let the desktop settings page PUT them; MarshalJSON below hides them from
	// GET responses so secrets never echo back to the frontend.
	BaiduAPIKey    string `yaml:"baidu_api_key,omitempty" json:"baidu_api_key,omitempty"`
	BaiduSecretKey string `yaml:"baidu_secret_key,omitempty" json:"baidu_secret_key,omitempty"`
	// BaiduEnc holds DPAPI-encrypted forms for disk persistence.
	BaiduAPIKeyEnc    string `yaml:"baidu_api_key_enc,omitempty" json:"-"`
	BaiduSecretKeyEnc string `yaml:"baidu_secret_key_enc,omitempty" json:"-"`
	// iFlytek-specific credentials (required when provider=xfyun).
	IFlytekAppID     string `yaml:"xfyun_app_id,omitempty" json:"xfyun_app_id,omitempty"`
	IFlytekAPIKey    string `yaml:"xfyun_api_key,omitempty" json:"xfyun_api_key,omitempty"`
	IFlytekAPISecret string `yaml:"xfyun_api_secret,omitempty" json:"xfyun_api_secret,omitempty"`
	// iFlytekEnc holds DPAPI-encrypted forms for disk persistence.
	IFlytekAppIDEnc     string `yaml:"xfyun_app_id_enc,omitempty" json:"-"`
	IFlytekAPIKeyEnc    string `yaml:"xfyun_api_key_enc,omitempty" json:"-"`
	IFlytekAPISecretEnc string `yaml:"xfyun_api_secret_enc,omitempty" json:"-"`
}

// MarshalJSON serialises VoiceCfg for API responses WITHOUT the credential
// plaintext: the desktop frontend can read the provider selection (and send
// credentials on PUT), but secrets are never echoed back over HTTP. The
// encrypted *_enc forms stay internal to the YAML disk format too.
func (v VoiceCfg) MarshalJSON() ([]byte, error) {
	type wire struct {
		Provider string `json:"provider,omitempty"`
	}
	return json.Marshal(wire{Provider: v.Provider})
}

// Default returns a Config populated with sensible defaults.
// The default security level is "local" — iCode NEVER sends data externally
// without explicit user consent. No telemetry, no tracking, no phone-home.
// OutputStyleDirective returns the behavioral directive appended to the system
// prompt for a given output style. Empty for "normal" (default).
func OutputStyleDirective(style string) string {
	switch strings.ToLower(strings.TrimSpace(style)) {
	case "concise":
		return "Answer style: be extremely concise. Get to the point in as few words as possible; skip preamble, restating the question, and closing summaries unless the user asks for detail."
	case "verbose":
		return "Answer style: be thorough and explanatory. Show your reasoning, include relevant examples, and give step-by-step detail."
	default:
		return ""
	}
}

// EffectiveLanguage resolves the locale that governs model output language.
// Precedence: project .icode/language file → language declaration inside
// ICODE.md ("language: en" within the first 40 lines) → global cfg.Language.
// This lets one repo demand English comments while the rest of the machine
// runs in Chinese. Empty when nothing is set.
func EffectiveLanguage(c *Config) string {
	if data, err := os.ReadFile(filepath.Join(".icode", "language")); err == nil {
		lang := strings.TrimSpace(string(data))
		switch lang {
		case "zh-CN", "zh-TW", "en":
			return lang
		}
	}
	if data, err := os.ReadFile("ICODE.md"); err == nil {
		lang := icodemdLanguage(string(data))
		if lang != "" {
			return lang
		}
	}
	if c != nil {
		return strings.TrimSpace(c.Language)
	}
	return ""
}

// icodemdLanguage extracts a "language: <locale>" directive from ICODE.md
// content (case-insensitive key, first 40 lines only). Returns "" when absent
// or not one of the supported locales.
func icodemdLanguage(content string) string {
	lines := strings.Split(content, "\n")
	if len(lines) > 40 {
		lines = lines[:40]
	}
	for _, l := range lines {
		l = strings.TrimSpace(l)
		l = strings.Trim(l, "*`_") // markdown emphasis around the directive
		lower := strings.ToLower(l)
		for _, prefix := range []string{"language:", "語言:", "语言:"} {
			if strings.HasPrefix(lower, strings.ToLower(prefix)) {
				v := strings.TrimSpace(l[len(prefix):])
				v = strings.Trim(v, "`*")
				switch v {
				case "zh-CN", "zh-TW", "en":
					return v
				}
			}
		}
	}
	return ""
}

// EffectiveSystemPrompt composes the runtime system prompt from the user's
// base prompt plus the output-style directive, any extra working dirs
// (/output-style, /add-dir), and the language directive derived from the
// effective locale (project .icode/language overrides global cfg.Language).
// Centralized so CLI startup and live slash-command changes stay consistent.
func EffectiveSystemPrompt(c *Config) string {
	if c == nil {
		return ""
	}
	base := strings.TrimSpace(c.Defaults.SystemPrompt)
	var parts []string
	if base != "" {
		parts = append(parts, base)
	}
	if d := OutputStyleDirective(c.Defaults.OutputStyle); d != "" {
		parts = append(parts, d)
	}
	if len(c.Defaults.ExtraDirs) > 0 {
		parts = append(parts, "Additional working directories you may read and reference beyond the current directory:\n"+strings.Join(c.Defaults.ExtraDirs, "\n"))
	}
	if d := LanguageDirective(EffectiveLanguage(c)); d != "" {
		parts = append(parts, d)
	}
	return strings.Join(parts, "\n\n")
}

// LanguageDirective returns the system-prompt instruction that pins the
// model's conversation language (replies AND reasoning) plus code-comment
// language to the configured UI locale. Empty for unknown locales — the model
// then follows the user's input language naturally.
func LanguageDirective(lang string) string {
	switch strings.TrimSpace(lang) {
	case "zh-CN":
		return "语言要求：始终使用简体中文与用户交流，包括所有解释、分析与思考过程（thinking）文本；" +
			"代码注释也用简体中文书写（除非用户明确要求英文注释或编辑的是已有英文注释的文件——保持该文件原有注释语言一致）。" +
			"标识符、commit 信息遵循项目现有惯例。"
	case "zh-TW":
		return "語言要求：始終使用繁體中文與使用者交流，包括所有解釋、分析與思考過程（thinking）文字；" +
			"程式碼註解亦以繁體中文撰寫（除非使用者明確要求英文註解，或編輯既有英文註解的檔案——維持該檔案原有註解語言一致）。" +
			"識別字、commit 訊息遵循專案現有慣例。"
	case "en":
		return "Language requirement: always communicate with the user in English, including all explanations, " +
			"analysis, and reasoning (thinking) text. Write code comments in English as well, unless the user " +
			"explicitly requests another language or you are editing a file whose existing comments are in a " +
			"different language — keep that file's comment language consistent. Identifiers and commit messages " +
			"follow the project's existing conventions."
	default:
		return ""
	}
}

func Default() *Config {
	return &Config{
		Language:      "zh-CN",
		SecurityLevel: SecForeignLLM,
		Defaults: DefaultCfg{
			Model:    "openrouter/free",
			Provider: "openrouter",
			Mode:     "agent",
			// 默认温度 0（本书 ch.23）：代码与工具判定任务需要确定性
			// （相同输入 → 相同输出）。用户可在配置或 /config 中调高。
			Temperature: 0,
			MaxTokens:   0,
			Cache:       true,
		},
		Providers: map[string]ProviderCfg{
			"deepseek":   {APIBase: "https://api.deepseek.com", Timeout: 120},
			"openrouter": {APIBase: "https://openrouter.ai/api/v1", Timeout: 120},
			"zhipu":      {APIBase: "https://open.bigmodel.cn/api/paas/v4", Timeout: 120},
			"kimi":       {APIBase: "https://api.moonshot.cn/v1", Timeout: 120},
			"nvidia":     {APIBase: "https://integrate.api.nvidia.com/v1", Timeout: 120},
			"sensenova":  {APIBase: "https://api.sensenova.cn/v1", Timeout: 120},
		},
		TUI: TUICfg{
			Theme:          "auto",
			SyntaxHL:       true,
			DiffMode:       "unified",
			ShowStatusLine: boolPtr(true),
		},
		Tools: ToolsCfg{
			BashTimeout: 120,
		},
		Permission: PermissionCfg{
			StrikeThreshold: 3,
		},
		Sandbox: SandboxCfg{
			Mode:           "auto",
			Network:        "deny",
			GrantWorkspace: boolPtr(true),
		},
		Routing: RoutingCfg{
			Mode: "embedding", // local, zero-token semantic routing by default
		},
		Server: ServerCfg{
			Port: 0,
			Host: "127.0.0.1",
		},
		Scheduler: SchedulerCfg{
			IdleStart: "00:00",
			IdleEnd:   "06:00",
		},
		Autostart: false,
		Update: UpdateCfg{
			AutoUpdate: true,
			Channel:    "github",
			IntervalH:  24,
		},
		LSP: LSPCfg{
			Enabled: true,
		},
		Knowledge: KnowledgeCfg{
			TopK: 5,
		},
		Notify: NotifyCfg{
			Enabled: true,
		},
		Logging: LoggingCfg{
			Level:      "info",
			MaxSizeMB:  10,
			MaxBackups: 3,
		},
		Voice: VoiceCfg{
			Provider: "zhipu", // default to zhipu (GLM-ASR), reuses existing key
		},
	}
}

// DefaultPath returns the canonical location for the user config file
// (~/.icode/config.yaml), used by the settings interface to persist changes.
func DefaultPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".icode/config.yaml"
	}
	return filepath.Join(home, ".icode", "config.yaml")
}

// LoadOrCreate reads config from disk, returning defaults (and NOT writing)
// when no file exists yet.
func LoadOrCreate() (*Config, error) {
	cfg, err := Load()
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

// Load reads config from the standard locations, one layer at a time:
// defaults < user < project < env < cli < managed. Each later layer may only
// change keys it actually mentions, so a personal setting can no longer
// silently undo a repository policy (the old order merged the home file last).
func Load() (*Config, error) {
	cfg := Default()
	cfg.layers = map[string]string{}
	cfg.rawLayers = map[string]map[string]any{}

	// 1. User tier — the operator's own file, weakest of the on-disk layers.
	if home, err := os.UserHomeDir(); err == nil {
		for _, name := range layerFiles[LayerUser] {
			if err := cfg.mergeLayerFile(LayerUser, filepath.Join(home, name)); err != nil {
				return nil, err
			}
		}
	}

	// 2. Project tier — checked into the repository, so it wins over personal
	//    settings (YAML then TOML, in the documented order). Lifecycle hooks
	//    carried by a project file are stripped unless the user explicitly
	//    trusted them: hooks run arbitrary shell commands and can override
	//    the permission gate, so a cloned (possibly malicious) repository
	//    must not be able to arm them just by shipping a config file. The
	//    trust flag is snapshotted BEFORE any project file loads so a repo
	//    cannot flip it itself.
	projectHooksTrusted := cfg.EnableProjectHooks
	for _, name := range layerFiles[LayerProject] {
		if err := cfg.mergeProjectLayerFile(name, projectHooksTrusted); err != nil {
			return nil, err
		}
	}

	// 3. Environment variable overrides
	applyEnvOverrides(cfg)
	recordEnvLayer(cfg)

	// 4. Command-line layer (set by the root command from its parsed flags).
	if err := cfg.applyCLILayer(); err != nil {
		return nil, err
	}

	// 5. Managed policy — outside every user-writable path, applied last so it
	//    outranks all of the above. A malformed policy file is a hard error:
	//    pretending it loaded would leave the machine unpinned in silence.
	for _, p := range ManagedPaths() {
		if err := cfg.mergeLayerFile(LayerManaged, p); err != nil {
			return nil, err
		}
	}

	// 6. Restore plaintext API keys from their encrypted disk form. Runs after
	// env overrides so an explicit env key wins over a persisted one.
	decryptConfigKeys(cfg)

	return cfg, nil
}

func applyEnvOverrides(cfg *Config) {
	if v := os.Getenv("ICODE_LANG"); v != "" {
		cfg.Language = v
	}
	if v := os.Getenv("DEEPSEEK_API_KEY"); v != "" {
		p := cfg.Providers["deepseek"]
		p.APIKey = v
		cfg.Providers["deepseek"] = p
	}
	if v := os.Getenv("OPENROUTER_API_KEY"); v != "" {
		p := cfg.Providers["openrouter"]
		p.APIKey = v
		cfg.Providers["openrouter"] = p
	}
	if v := os.Getenv("ZHIPU_API_KEY"); v != "" {
		p := cfg.Providers["zhipu"]
		p.APIKey = v
		cfg.Providers["zhipu"] = p
	}
	if v := os.Getenv("KIMI_API_KEY"); v != "" {
		p := cfg.Providers["kimi"]
		p.APIKey = v
		cfg.Providers["kimi"] = p
	}
}

// Save writes the current config to disk under the write lock. Prefer
// WithLock + SaveLocked when mutating several fields and persisting atomically.
func (c *Config) Save(path string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.SaveLocked(path)
}

// SaveLocked writes the current config to disk WITHOUT taking the lock — the
// caller MUST already hold the write lock (e.g. inside WithLock). Used so a
// batch mutation + persist is atomic; calling it outside a held lock races.
func (c *Config) SaveLocked(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}

	data, err := yaml.Marshal(c)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	data, err = encryptSecretFields(data)
	if err != nil {
		return fmt.Errorf("encrypt secrets: %w", err)
	}

	// Write to a same-directory temp file, fsync, then rename over the target:
	// a crash or a concurrent reader can never observe a truncated config, and
	// the old file stays intact until the rename atomically swaps it.
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}

	// 0600: config.yaml holds encrypted API keys. Group-readable (0640) or
	// world-readable (0644) would expose them on shared machines; DPAPI also
	// binds them to the current user, so owner-only mode matches the trust.
	if err := tmp.Chmod(0600); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("replace config: %w", err)
	}
	return nil
}

// encryptSecretFields rewrites every plaintext api_key in the marshalled YAML
// into its DPAPI-encrypted api_key_enc form. It operates on the marshalled
// bytes rather than the in-memory Config so the plaintext keys stay available
// at runtime while only ciphertext reaches the disk.
func encryptSecretFields(data []byte) ([]byte, error) {
	var root map[string]any
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if providers, ok := root["providers"].(map[string]any); ok {
		for name, v := range providers {
			if pm, ok := v.(map[string]any); ok {
				encryptKey(pm)
				encryptGrant(pm)
				providers[name] = pm
			}
		}
	}
	if mm, ok := root["multimodal"].(map[string]any); ok {
		encryptKey(mm)
	}
	if mcpList, ok := root["mcp"].([]any); ok {
		for _, item := range mcpList {
			if mm, ok := item.(map[string]any); ok {
				encryptHeaders(mm)
			}
		}
	}
	if voice, ok := root["voice"].(map[string]any); ok {
		// ASR credentials are secrets too: encrypt the plaintext fields into
		// their *_enc forms before they reach disk, mirroring providers.
		for _, k := range []string{"baidu_api_key", "baidu_secret_key", "xfyun_app_id", "xfyun_api_key", "xfyun_api_secret"} {
			encKey := k + "_enc"
			if val, ok := voice[k].(string); ok && val != "" {
				if enc, err := secure.Encrypt(val); err == nil {
					voice[encKey] = enc
					delete(voice, k)
				}
			}
		}
	}
	return yaml.Marshal(root)
}

func encryptKey(m map[string]any) {
	key, ok := m["api_key"].(string)
	if !ok || key == "" {
		return
	}
	enc, err := secure.Encrypt(key)
	if err != nil {
		// The key still goes to disk in plaintext — dropping it would lose the
		// user's credential. Say so loudly instead of failing open quietly.
		log.Printf("[icode config] cannot encrypt api_key (%v); it will be stored in plaintext", err)
		return
	}
	m["api_key_enc"] = enc
	delete(m, "api_key")
}

// encryptGrant moves a provider's OAuth refresh token into its encrypted
// refresh_token_enc form before it reaches disk, mirroring encryptKey. The
// access token is not touched here — it already lives in api_key and rides the
// same encryption path.
func encryptGrant(pm map[string]any) {
	g, ok := pm["grant"].(map[string]any)
	if !ok {
		return
	}
	rt, ok := g["refresh_token"].(string)
	if !ok || rt == "" {
		return
	}
	enc, err := secure.Encrypt(rt)
	if err != nil {
		log.Printf("[icode config] cannot encrypt refresh_token (%v); it will be stored in plaintext", err)
		return
	}
	g["refresh_token_enc"] = enc
	delete(g, "refresh_token")
	pm["grant"] = g
}

// encryptHeaders encrypts an MCP server's request headers map (frequently
// holds Authorization bearer tokens) into the headers_enc ciphertext field.
func encryptHeaders(m map[string]any) {
	hdr, ok := m["headers"].(map[string]any)
	if !ok || len(hdr) == 0 {
		return
	}
	data, err := json.Marshal(hdr)
	if err != nil {
		return
	}
	enc, err := secure.Encrypt(string(data))
	if err != nil {
		return
	}
	m["headers_enc"] = enc
	delete(m, "headers")
}

// decryptConfigKeys restores plaintext API keys from their encrypted disk form
// after loading. Keys already set (e.g. by env overrides) are left untouched.
func decryptConfigKeys(cfg *Config) {
	for name, p := range cfg.Providers {
		if p.APIKey == "" && p.APIKeyEnc != "" {
			if dec, err := secure.Decrypt(p.APIKeyEnc); err == nil {
				p.APIKey = dec
			}
			cfg.Providers[name] = p
		}
		if p.Grant != nil && p.Grant.RefreshToken == "" && p.Grant.RefreshTokenEnc != "" {
			if dec, err := secure.Decrypt(p.Grant.RefreshTokenEnc); err == nil {
				p.Grant.RefreshToken = dec
				cfg.Providers[name] = p
			}
		}
	}
	if cfg.Multimodal.APIKey == "" && cfg.Multimodal.APIKeyEnc != "" {
		if dec, err := secure.Decrypt(cfg.Multimodal.APIKeyEnc); err == nil {
			cfg.Multimodal.APIKey = dec
		}
	}
	for i := range cfg.MCP {
		mc := &cfg.MCP[i]
		if len(mc.Headers) == 0 && mc.HeadersEnc != "" {
			if dec, err := secure.Decrypt(mc.HeadersEnc); err == nil {
				var h map[string]string
				if json.Unmarshal([]byte(dec), &h) == nil && len(h) > 0 {
					mc.Headers = h
				}
			}
		}
	}
	// Restore plaintext ASR credentials from their encrypted disk forms so the
	// /voice command can use them without re-entering keys after a restart.
	v := &cfg.Voice
	if v.BaiduAPIKey == "" && v.BaiduAPIKeyEnc != "" {
		if dec, err := secure.Decrypt(v.BaiduAPIKeyEnc); err == nil {
			v.BaiduAPIKey = dec
		}
	}
	if v.BaiduSecretKey == "" && v.BaiduSecretKeyEnc != "" {
		if dec, err := secure.Decrypt(v.BaiduSecretKeyEnc); err == nil {
			v.BaiduSecretKey = dec
		}
	}
	if v.IFlytekAppID == "" && v.IFlytekAppIDEnc != "" {
		if dec, err := secure.Decrypt(v.IFlytekAppIDEnc); err == nil {
			v.IFlytekAppID = dec
		}
	}
	if v.IFlytekAPIKey == "" && v.IFlytekAPIKeyEnc != "" {
		if dec, err := secure.Decrypt(v.IFlytekAPIKeyEnc); err == nil {
			v.IFlytekAPIKey = dec
		}
	}
	if v.IFlytekAPISecret == "" && v.IFlytekAPISecretEnc != "" {
		if dec, err := secure.Decrypt(v.IFlytekAPISecretEnc); err == nil {
			v.IFlytekAPISecret = dec
		}
	}
}

// WithLock runs fn while holding the config write lock. Mutations to config
// fields (especially the Providers/Models maps) plus any persistence inside fn
// are therefore atomic with respect to readers and other writers.
//
// NOTE: fn must mutate the Config via direct field assignment (e.g.
// c.Providers[name] = pc) — calling a method that takes the lock again inside
// fn (SetProvider, UpsertMCP, UpsertModel, Save) deadlocks, since Go's write
// lock is not reentrant. SaveLocked is the exception (it is lock-free by
// design and meant to be called here).
func (c *Config) WithLock(fn func() error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fn()
}

// UpsertMCP adds or replaces an MCP server configuration entry.
func (c *Config) UpsertMCP(m MCPServerCfg) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.MCP {
		if c.MCP[i].Name == m.Name {
			c.MCP[i] = m
			return
		}
	}
	c.MCP = append(c.MCP, m)
}

// RemoveMCP deletes an MCP server configuration entry by name.
func (c *Config) RemoveMCP(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	filtered := c.MCP[:0]
	for _, mc := range c.MCP {
		if mc.Name != name {
			filtered = append(filtered, mc)
		}
	}
	c.MCP = filtered
}

// APIKey returns the API key for a provider (config → env fallback).
func (c *Config) APIKey(provider string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if p, ok := c.Providers[provider]; ok && p.APIKey != "" {
		return p.APIKey
	}
	return ""
}

// Provider returns a copy of a provider config entry.
func (c *Config) Provider(name string) (ProviderCfg, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	pc, ok := c.Providers[name]
	return pc, ok
}

// SetProvider inserts or replaces a provider config entry. Use inside
// WithLock when you also need to persist atomically.
func (c *Config) SetProvider(name string, pc ProviderCfg) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Providers[name] = pc
}

// DeleteProvider removes a provider config entry.
func (c *Config) DeleteProvider(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.Providers, name)
}

// ProvidersCopy returns a shallow copy of the provider map, safe for iteration
// while other goroutines mutate the config.
func (c *Config) ProvidersCopy() map[string]ProviderCfg {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make(map[string]ProviderCfg, len(c.Providers))
	for k, v := range c.Providers {
		out[k] = v
	}
	return out
}

// ModelsCopy returns a copy of the custom-models slice, safe for iteration.
func (c *Config) ModelsCopy() []ModelCfg {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]ModelCfg, len(c.Models))
	copy(out, c.Models)
	return out
}

// WithRLock runs fn while holding the config read lock.
func (c *Config) WithRLock(fn func()) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	fn()
}

// UpsertModel adds or updates a model entry, persisting the change.
// The ID is derived from Provider+ModelID; a matching entry is replaced.
func (c *Config) UpsertModel(m ModelCfg) {
	if m.Provider == "" || m.ModelID == "" {
		return
	}
	if m.ID == "" {
		m.ID = ModelKey(m.Provider, m.ModelID)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.Models {
		if c.Models[i].ID == m.ID {
			c.Models[i] = m
			return
		}
	}
	c.Models = append(c.Models, m)
}

// DeleteModel removes a model entry by its stable ID.
func (c *Config) DeleteModel(id string) bool {
	if id == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.Models {
		if c.Models[i].ID == id {
			c.Models = append(c.Models[:i], c.Models[i+1:]...)
			return true
		}
	}
	return false
}

// FindModel returns a model entry by stable ID.
func (c *Config) FindModel(id string) (ModelCfg, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, m := range c.Models {
		if m.ID == id {
			return m, true
		}
	}
	return ModelCfg{}, false
}

// ModelDisplayName returns the user-overridden display name for a
// provider/model_id pair, or "" when no override exists.
func (c *Config) ModelDisplayName(provider, modelID string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, m := range c.Models {
		if m.Provider == provider && m.ModelID == modelID && m.Name != "" {
			return m.Name
		}
	}
	return ""
}

// ModelOverride returns the stored entry for a provider/model pair, tolerating
// either id convention (a bare vendor id or the composite "provider/model"),
// because callers receive whichever the registry happens to use.
func (c *Config) ModelOverride(provider, modelID string) (ModelCfg, bool) {
	if provider == "" || modelID == "" {
		return ModelCfg{}, false
	}
	bare := VendorModelID(provider, modelID)
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, m := range c.Models {
		if m.Provider != provider {
			continue
		}
		if m.ModelID == bare || m.ModelID == modelID || m.ID == modelID || m.ID == ModelKey(provider, bare) {
			return m, true
		}
	}
	return ModelCfg{}, false
}

// ModelGeneration reports the per-model generation overrides for a model.
//
// temperature is nil when the user has not set it, so an explicit 0 survives
// the round trip; topP and maxOutput are 0 when unset. ok is false when the
// model has no stored entry at all. The signature matches
// conversation.ModelParamsResolver, so hosts can pass this method value
// straight to Engine.SetModelParamsResolver — it binds the live config
// pointer, meaning later edits apply without re-wiring.
func (c *Config) ModelGeneration(provider, modelID string) (temperature *float64, topP float64, maxOutput int, ok bool) {
	m, found := c.ModelOverride(provider, modelID)
	if !found {
		return nil, 0, 0, false
	}
	if m.TopP != nil {
		topP = *m.TopP
	}
	return m.Temperature, topP, m.MaxOutput, true
}
