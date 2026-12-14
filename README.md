# iCode · [![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE) [![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go)](https://go.dev) [![Version](https://img.shields.io/badge/version-0.5.3-blue)](CHANGELOG.md)

> **Multi-Model AI Coding Agent** — terminal-native, multi-provider, cache-first coding companion.

iCode is an open-source AI coding agent with a unified experience across **CLI (TUI), desktop (WebView2), and a VS Code extension**. It supports **14 built-in LLM providers (60+ models)** out of the box, plus any OpenAI-compatible endpoint, and keeps model lists fresh with a one-click auto-update system. Its **cache-first token optimization** keeps repeated context on the provider's prefix cache, where a measured hit rate of up to **94%** has been observed (billed tokens, not prompt size — actual savings depend on how much of the prompt repeats).

> 中文文档请见 [README_zh.md](README_zh.md)。

## Why iCode?

| Feature | iCode | Claude Code | Cursor |
|---------|-------|-------------|--------|
| **Chinese providers** | 7 domestic (DeepSeek, Zhipu, Kimi, etc.) | ❌ | ❌ |
| **One-click model update** | ✅ live vendor APIs + deprecation detection | ❌ | ❌ |
| **Cache-first savings** | ✅ up to 94% measured cache-hit on repeated context, 5-layer pipeline | Partial | ❌ |
| **Native zh-CN/zh-TW** | ✅ full UI + help | ❌ | Partial |
| **Surfaces** | CLI + Desktop + VS Code + ACP | CLI only | Desktop only |
| **Local zero-cost routing** | ✅ embedding classifier, zero tokens | ❌ | ❌ |
| **Open source** | Apache-2.0 | Proprietary | Proprietary |
| **MCP protocol** | ✅ stdio + SSE | ✅ | ❌ |
| **Permission modes** | Plan / Agent / Auto / YOLO | Partial | YOLO only |

## Quick Start

```bash
# Build from source
git clone https://github.com/ponygates/icode.git
cd icode
go build -o icode .                                          # Linux / macOS
go build -ldflags="-s -w" -o icode.exe .                        # Windows (console subsystem; do NOT add -H windowsgui — it breaks the CJK IME bridge); desktop via `icode desktop`

# Configure your first API key
./icode auth set --provider deepseek --key sk-your-key-here

# Start an interactive session (or just ./icode)
./icode chat

# Non-interactive single prompt (script/CI friendly)
./icode exec -p "Explain this project architecture"
./icode -P "fix the failing test" --output-format json

# Version & diagnostics
./icode version
./icode doctor
```

### Desktop App

```bash
icode desktop          # native WebView2 window (Windows) / tray + browser (macOS, Linux)
# frontend dev mode from source:
cd desktop && npm install && npm run dev
```

The desktop app ships with a system tray + global hotkey, multi-tab sessions, workspaces, a Git workbench, a skill marketplace, a token-savings dashboard, and self-update.

## Supported Providers

### Chinese Providers
| Provider | Models | Cache | Notes |
|----------|--------|-------|-------|
| **DeepSeek** | V3, R1 | ✅ Yes | up to 94% cache hit (measured peak) |
| **Zhipu (智谱)** | GLM-4-Plus, GLM-4-Flash | — | Flash: 2M free tokens/day |
| **Kimi (月之暗面)** | moonshot-v1 8K/128K | — | 128K context window |
| **Volcengine (火山方舟)** | Doubao Pro/Lite 32K | — | ByteDance ecosystem |
| **Tencent (腾讯混元)** | Hunyuan Pro, Lite | — | Up to 10M free tokens/day |
| **Huawei (华为盘古)** | Pangu 4.0 Pro/Code | — | Enterprise-grade |
| **SCNET (国家超算)** | Chat, Code | — | Subsidized pricing |

### International & Others
| Provider | Models | Cache |
|----------|--------|-------|
| **Anthropic** | Claude Sonnet 4, Haiku 4 | ✅ Prompt caching |
| **OpenRouter** | Auto, Free, GPT-4o, Claude, Gemini | — |
| **NVIDIA** | NIM series | — |
| **Agnes / SenseNova / Ollama** | own series + local models | Partial |
| **Any OpenAI-compatible endpoint** | openai_compat (50+) | depends |

*"Fetch models" pulls the vendor's live `/models` list with checkbox enablement; additions and deprecations are detected automatically (2 consecutive misses before deprecation).*

## Cache-First Token Optimization

1. **Immutable Prefix** — system prompt + tool definitions at position 0, never mutated between turns
2. **Append-Only Log** — messages accumulate in strict order; no in-place edits that break cache
3. **Volatile Scratch** — tool results are ephemeral and rebuilt each turn
4. **Smart Compaction** — early messages summarized and folded when context overflows
5. **Per-Provider Strategies** — byte-stable prefixes for DeepSeek, `cache_control` markers for Anthropic

> **The prefix never bloats**: full SKILL.md bodies are NOT embedded in the immutable prefix — only a compact skill index lives there; the model loads a skill on demand via the `use_skill` tool (the body lands in the volatile scratch zone).

### Five-Layer Compression Pipeline (all active)
1. **Snip** — zero-cost removal of empty / rejected turns
2. **Dedup** — identical `tool+args` output collapses to a placeholder
3. **Microcompact** — folds inter-turn tool results into placeholders
4. **Context Fold** — summarizes early turns when over threshold
5. **Budget** — hard caps (read 50K / bash 30K / grep 20K / global 200K), head+tail kept, middle elided

Run `/token` (TUI) or watch the desktop TokenBar's "🪙 Saved" chip for live savings; the analytics page shows cross-session trends.

## Commands

```bash
icode                    # interactive TUI session (default command)
icode chat               # equivalent
icode -P "prompt"        # print mode: non-interactive single prompt
icode exec -p "prompt"   # single-shot execution (legacy alias, kept for compat)
icode auth set --provider --key  # configure API keys
icode model              # list all available models
icode model --refresh    # update the model list from providers
icode doctor             # system health check (version/platform/providers/DB)
icode server --port 0    # start the HTTP API server (desktop/extension)
icode desktop            # launch the desktop app
icode upgrade            # check for updates and self-update
```

### Slash Commands in Chat (72+)

| Category | Commands |
|----------|----------|
| **Sessions** | `/new` `/session` `/sessions` `/resume` `/fork` `/branch` `/rename` `/clear` `/restore` `/wipe` `/search` `/export` `/share` `/replay` |
| **Model/Mode** | `/model` `/mode` `/plan` `/admin` `/preset` `/zen` `/output-style` |
| **Context/Cost** | `/token` `/cost` `/usage` `/context` `/compact` `/summarize` `/budget` `/goal` |
| **Files/Code** | `/diff` `/review` `/apply` `/reject` `/undo` `/rewind` `/checkpoint` `/lsp` `/init` |
| **Ecosystem** | `/mcp` `/agents` `/skills` `/teams` `/kb` `/hooks` `/memory` `/todo` `/add-dir` |
| **System** | `/help` `/doctor` `/keys` `/config` `/status` `/permissions` `/security` `/lang` `/update` `/bug` `/exit` |

> The desktop and TUI share the same slash-command layer; unknown commands are forwarded to `/api/slash`.

## iBot Resident Agent Squad

iCode ships with a resident bot squad — @-mention delegation, automatic task
flow, and summarized reports, like a chat group. You hand a task to the leader
bot ★lead; it decomposes the work, @-delegates to members (coder writes,
reviewer reviews), and the summary flows back to your UI.

### Built-in Squad

| Bot | Role | Notes |
|-----|------|-------|
| ★lead | Leader | Takes tasks, decomposes, delegates, collects summaries, reports |
| coder | Coding | Works in an isolated worktree, commits to a dedicated branch |
| reviewer | Review | Reviews coder's output and reports findings |

### Three Frontends, One Squad

- **TUI**: `/bots` (squad status), `/bots tell <task>` (delegate to the leader), `/bots create <one-line description>` (AI-forges a new bot), `/bots approve|deny` (tool approvals) — 18 subcommands total (see `/help`)
- **Desktop**: the Bots page — delegation, approval queue, leader report card, AI forge
- **HTTP API**: `GET /api/bots` (squad status + latest report), `POST /api/bots/tell|create|approve|deny`, …

### Custom Bots

Drop a Markdown file at `~/.icode/ibots/<name>.md` (global) or
`.icode/ibots/<name>.md` (per project): frontmatter declares the parameters,
the body is the system prompt. The file name is the bot name.

```markdown
---
description: A bot that writes unit tests only
model: deepseek/deepseek-chat     # empty = inherit the session model
tools: [read_file, write_file, edit_file, bash]  # empty = all tools
max_rounds: 8                    # per-round tool-loop cap
daily_token_budget: 1000000      # daily budget
memory: project                  # user | project | local, cross-session memory
isolation: worktree              # work in a dedicated git worktree
wake_keywords: [test, coverage]  # keyword wake-up via /bots wake
---
You are a test engineer: given a task, add table-driven unit tests …
```

> Or just run `/bots create <one-line description>` and let the AI generate
> this file and join the group for you.

### Guardrails

- **Daily budget**: file-based bots default to 1M tokens/day; exceeding stops the bot
- **Approvals**: bot tool calls go through the same permission prompts as the main session (TUI `/bots approve|deny`, desktop approval queue)
- **Isolation**: `isolation: worktree` bots edit code in a dedicated git worktree and commit to their own branch
- **Concurrency**: at most 3 bots run concurrently; the event loop recovers from panics

## Permission Modes

| Mode | Description |
|------|-------------|
| **Plan** | Read-only survey. No file writes or command execution. |
| **Agent** | Each tool call requires approval (A=allow, D=deny, S=session-allow) |
| **Auto** | A classifier auto-approves safe operations; sensitive ones still ask |
| **YOLO** | Auto-approve within configured bounds. Dangerous commands still blocked. |

Customize per-tool rules in `~/.icode/config.yaml` and `hooks.yaml`; repeated blocks auto-downgrade to manual mode.

## Kernel Sandbox

Permission modes decide whether a command is *asked about*; the sandbox decides what it *can reach* once it runs. Three entry points reach a shell, and the third one is deliberately different:

| Entry point | Confined by default | Setting |
|---|---|---|
| `bash` tool (foreground) | yes | `sandbox.mode` |
| `run_in_background` tasks | yes | `sandbox.mode` |
| `!` user commands in the TUI | **no** | `sandbox.confine_user_shell` |

`!` commands are typed by the machine's owner rather than generated by a model, so confining them by default would break `git push` (no network) and `!code .` (no access outside the project). When the sandbox is on but that setting is off, iCode says so once per session instead of letting "sandbox enabled" imply more than it does.

```yaml
sandbox:
  mode: auto              # auto | on | off
  network: deny           # deny | allow (all-or-nothing; no per-host rules)
  grant_workspace: true   # add an ACE so confined commands can use the project dir
  writable_paths: []      # extra directories, e.g. toolchain caches
  confine_user_shell: false
```

Confinement is enforced by the kernel. Each backend describes what it actually restricts:

| Platform | Backend | Needs | Boundary |
|---|---|---|---|
| Windows | AppContainer | — | no filesystem access outside the granted directories, no network unless allowed |
| Linux | bubblewrap | `bwrap` in `PATH` | mount namespace: `/` read-only, the workspace bound read-write, private `/tmp`, network namespace unless allowed |
| macOS | `sandbox-exec` | built in | writes limited to the workspace and toolchain caches, network denied, credential stores unreadable |

A backend is installed only after a self-test that runs a harmless command through the exact invocation it will use at runtime. If that fails — `bwrap` missing, unprivileged user namespaces disabled, a profile that will not parse — `mode: auto` runs unconfined and says so, and `mode: on` refuses to run shell commands at all. Neither falls back silently.

The Windows and Linux backends have been verified end to end. The macOS backend compiles and passes its unit tests but has not been run on a Mac yet; treat its boundary as unverified until it is.

Because a confined command on Windows cannot read or write outside what it has been granted, iCode writes an inheritable access-control entry into each project directory it runs in. Those entries are listed under **Settings → Security sandbox → Granted directories** and can be revoked one by one; the record lives in `~/.icode/sandbox_grants.json`. The first time a directory is granted, the command's own output says so — a permission the user can only discover by running `icacls` is not one they agreed to. The Linux and macOS backends change no filesystem permissions at all: they express the same grant inside the process's namespace, so there is nothing to list or undo.

## MCP Integration

Both stdio and SSE transports are supported.

```yaml
mcp:
  - name: filesystem
    type: stdio
    command: npx
    args: ["-y", "@modelcontextprotocol/server-filesystem", "/path/to/dir"]
    enabled: true
```

MCP tools are injected as `mcp_<server>_<tool>` and usable directly in conversations; WorkBuddy users get automatic bridging of `~/.workbuddy/mcp.json`.

## Installation

### Package managers
```bash
# npm — cross-platform launcher, pulls the matching prebuilt binary
npm install -g icode

# Homebrew (macOS / Linux)
brew install ponygates/tap/icode

# Scoop (Windows)
scoop bucket add icode https://github.com/ponygates/icode
scoop install icode

# WinGet (Windows)
winget install PonyGates.iCode
```

> Every channel verifies against the same release `checksums.txt`. The npm and
> winget packages are generated at release time by `scripts/gen_npm_packages.sh`
> and `scripts/gen_winget_manifest.sh`; Homebrew/Scoop manifests live at
> `scripts/homebrew/icode.rb` and `scripts/scoop/icode.json`.

### One-line installer (Linux / macOS)
```bash
curl -fsSL https://raw.githubusercontent.com/ponygates/icode/master/install.sh | bash
```

### From Source
```bash
go install github.com/ponygates/icode@latest
```

### Pre-built Binaries
Download from [GitHub Releases](https://github.com/ponygates/icode/releases) — headless CLI covers win/linux/darwin/freebsd amd64+arm64; desktop builds are native per platform.

> **Release signing status:** every asset has a sha256 entry in `checksums.txt`,
> but the minisign release key has not been provisioned yet (the public key
> embedded in the binary is still a placeholder). `icode upgrade` therefore
> **fails closed** — it refuses to install anything it cannot signature-verify.
> Until signing is enabled, update manually: download the new binary, check its
> sha256 against `checksums.txt`, then replace the old executable. Developer
> builds can explicitly opt down to checksum-only installs with
> `ICODE_UPDATE_ALLOW_UNSIGNED=1` (prints a security warning). `icode doctor`
> reports the current signing status.

## Development

```bash
# Build & test everything
go build ./... && go vet ./... && go test ./...

# Full binary (CLI + desktop combined)
build.bat                    # Windows: frontend + Go in one step
build.bat --cli              # CLI only (no embedded frontend)

# Headless CLI (cross-compile, no CGO)
CGO_ENABLED=0 go build -tags nogui -o icode .

# Desktop frontend
cd desktop && npm install && npm run dev
npx tsc --noEmit && npm test # type-check + unit tests

# VS Code extension
cd vscode && npm run compile
```

## Roadmap

- [x] **0.1.0 baseline**: multi-provider access, cache-first optimization, 38 tools, three-surface experience, security & privacy, skill/MCP/RAG ecosystem (consolidating 53 historical releases — see [CHANGELOG](CHANGELOG.md))
- [x] **0.1.3 security hardening**: CSRF/same-origin guard, fetch SSRF blocking (`internal/netsec`), directory sandbox (AllowedPaths), registry locking, API-key redaction — plus per-launch Bearer token now required on all privileged mutating endpoints (shell/config/permission/update), loopback included; port file carries the token for first-party clients (desktop / VS Code)
- [ ] **Next**: mesh token rotation, splitting the large frontend components, more live provider integrations
- [ ] **Long term**: community skill marketplace, richer hooks coverage

## License

Apache-2.0 © 2025 iCode Contributors
