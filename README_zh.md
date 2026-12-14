# iCode · [![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE) [![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go)](https://go.dev) [![Version](https://img.shields.io/badge/version-0.5.3-blue)](CHANGELOG.md)

> **多模型 AI 编程 Agent** — 终端原生、多厂商支持、缓存优先的编程助手。

iCode 是一款开源的 AI 编程代理，提供 **CLI（TUI）、桌面版（WebView2）、VS Code 扩展** 三端统一体验。开箱即用 **14 家大模型厂商、60+ 个模型**，支持任意 OpenAI 兼容端点即插即用；一键更新系统持续同步最新模型列表。基于 **Cache-First Token 优化** 架构，重复上下文尽量命中厂商的前缀缓存；已观测到最高 **94% 的缓存命中率**（指计费 token，而非提示词体积，实际节省取决于重复上下文占比）。

## 为什么选择 iCode？

| 功能 | iCode | Claude Code | Cursor |
|------|-------|-------------|--------|
| **国内大模型** | DeepSeek/智谱/Kimi/火山/腾讯/华为/SCNET 等 7 家 | ❌ | ❌ |
| **一键模型更新** | ✅ 厂商 API 实时拉取 + 下架检测 | ❌ | ❌ |
| **Cache-First 节省** | ✅ 重复上下文实测最高 94% 缓存命中，五层压缩管道 | 部分支持 | ❌ |
| **简繁中文原生** | ✅ 完整界面 + 帮助（zh-CN/zh-TW/en） | ❌ | 部分 |
| **多端形态** | ✅ CLI + 桌面 + VS Code 扩展 + ACP | 仅 CLI | 仅桌面 |
| **本地零成本路由** | ✅ Embedding 语义分类不花一个 token | ❌ | ❌ |
| **开源协议** | Apache-2.0 | 闭源 | 闭源 |
| **MCP 协议** | ✅ stdio + SSE | ✅ | ❌ |
| **权限模式** | Plan / Agent / Auto / YOLO 四级 | 部分 | 仅自动 |

## 快速开始

```bash
# 源码构建
git clone https://github.com/ponygates/icode.git
cd icode
go build -o icode .                                          # Linux / macOS
go build -ldflags="-s -w" -o icode.exe .                        # Windows（控制台子系统，勿加 -H windowsgui——会破坏中文输入法桥接）；桌面版用 icode desktop

# 配置 API 密钥
./icode auth set --provider deepseek --key sk-你的密钥

# 启动交互式对话（或直接 ./icode）
./icode chat

# 单条指令执行（脚本/CI 友好）
./icode exec -p "解释这个项目的架构"
./icode -P "修复失败的测试" --output-format json

# 查看版本与系统诊断
./icode version
./icode doctor
```

### 桌面版

```bash
icode desktop          # 已安装 iCode 时直接启动（原生 WebView2 窗口）
# 或从源码运行前端开发模式：
cd desktop && npm install && npm run dev
```

桌面版含系统托盘 + 全局热键、多标签会话、工作区、Git 工作台、技能市场、Token 节省仪表盘与自动更新。

## 支持的大模型

### 国内厂商
| 厂商 | 代表模型 | 缓存 | 备注 |
|------|---------|------|------|
| **DeepSeek** | V3、R1 | ✅ 支持 | 缓存命中率实测峰值 94% |
| **智谱 AI** | GLM-4-Plus、GLM-4-Flash | — | Flash 每日 200 万 Token 免费 |
| **月之暗面 Kimi** | moonshot-v1 8K/128K | — | 最大 128K 上下文 |
| **火山方舟** | 豆包 Pro/Lite 32K | — | 字节跳动生态 |
| **腾讯混元** | 混元 Pro、Lite | — | 每日最高 1000 万 Token 免费 |
| **华为盘古** | 盘古 4.0 Pro/Code | — | 企业级大模型 |
| **国家超算 SCNET** | Chat、Code | — | 超算算力补贴价格 |

### 国际厂商与其他
| 厂商 | 代表模型 | 缓存 |
|------|---------|------|
| **Anthropic** | Claude Sonnet 4、Haiku 4 | ✅ Prompt Caching |
| **OpenRouter** | Auto、Free、GPT-4o、Claude、Gemini | — |
| **NVIDIA** | NIM 系列 | — |
| **Agnes / SenseNova / Ollama** | 各自系列 + 本地模型 | 部分 |
| **任意 OpenAI 兼容端点** | openai_compat 即插即用（50+） | 视端点 |

*「获取模型」实时拉取厂商 `/models` 清单，勾选启用；新增/下架自动检测（连续 2 次确认才标记下架）。*

## 技术架构

```
┌──────────────────────────────────────────────────────────┐
│                       表现层                              │
│  ┌──────────┐  ┌───────────────┐  ┌───────────────────┐  │
│  │ CLI / TUI │  │ WebView2+React │  │ VS Code / ACP /   │  │
│  │  (ANSI)  │  │  (React + TS)  │  │    HTTP API       │  │
│  └────┬─────┘  └───────┬───────┘  └─────────┬─────────┘  │
│       └────────────┬───┴────────────────────┘            │
│  ┌─────────────────┴──────────────────────────────────┐  │
│  │                 应用核心 (Go)                        │  │
│  │  会话 → 对话引擎 → 权限门 → 工具注册表（38 个）        │  │
│  │  技能 / MCP / 子代理团队 / Hooks / LSP / RAG / 调度   │  │
│  └─────────────────────┬──────────────────────────────┘  │
│  ┌─────────────────────┴──────────────────────────────┐  │
│  │                   智能层                             │  │
│  │  模型路由 │ Token 优化器 │ Prompt 构建 │ 模型自动更新   │  │
│  └─────────────────────┬──────────────────────────────┘  │
│  ┌─────────────────────┴──────────────────────────────┐  │
│  │  DeepSeek │ 智谱 │ Kimi │ 火山 │ 腾讯 │ 华为 │ SCNET │  │
│  │  NVIDIA │ Ollama │ OpenRouter │ Anthropic │ Agnes   │  │
│  │  SenseNova │ openai_compat（任意兼容端点）            │  │
│  └────────────────────────────────────────────────────┘  │
├──────────────────────────────────────────────────────────┤
│  数据: SQLite（WAL）│ 文件系统 │ 检查点（git worktree）    │
└──────────────────────────────────────────────────────────┘
```

## Cache-First Token 优化（核心优势）

1. **不可变前缀** — system prompt + 工具定义固定在位置 0，轮次间绝不修改
2. **仅追加日志** — 消息严格按序追加，无原地编辑，保证缓存稳定
3. **易失草稿区** — 工具结果每轮重建，用完即弃
4. **智能压缩** — 上下文溢出时自动摘要折叠
5. **分厂商策略** — DeepSeek 字节稳定前缀，Anthropic `cache_control` 标记

> **前缀绝不膨胀**：技能（SKILL.md）完整正文不进入不可变前缀——前缀只放紧凑索引，模型按需用 `use_skill` 拉取正文。无论装多少技能，前缀大小与缓存命中率都稳定。

### 五层压缩管道（全活）
1. **Snip** — 零成本滤掉空轮、被拒轮
2. **Dedup** — 相同 `工具+参数` 的输出第二次起替换为占位符
3. **Microcompact** — 跨轮把工具结果折叠为占位符
4. **Context Fold** — 超阈值时把早期多轮摘要注入上下文
5. **Budget** — 硬性上限（read 50K / bash 30K / grep 20K / 全局 200K），头尾保留中间省略

运行 `/token`（TUI）或查看桌面端 TokenBar「🪙 已节省」可看实时节省量；分析页有跨会话全局趋势。

## 命令列表

```bash
icode                    # 交互式 TUI 对话（默认命令）
icode chat               # 等效
icode -P "指令"           # 打印模式：非交互执行单次 prompt
icode exec -p "指令"      # 单次执行（旧入口，保留兼容）
icode auth set --provider --key   # 配置 API 密钥
icode model              # 查看所有可用模型
icode model --refresh    # 一键更新模型列表
icode doctor             # 系统健康诊断（版本/平台/Provider/数据库）
icode server --port 0    # 启动 HTTP API 服务（桌面版/扩展使用）
icode desktop            # 启动桌面版
icode upgrade            # 检查并自更新
```

### 交互模式斜杠命令（72+）

| 类别 | 命令 |
|------|------|
| **会话** | `/new` `/session` `/sessions` `/resume` `/fork` `/branch` `/rename` `/clear` `/restore` `/wipe` `/search` `/export` `/share` `/replay` |
| **模型/模式** | `/model` `/mode` `/plan` `/admin` `/preset` `/zen` `/output-style` |
| **上下文/成本** | `/token` `/cost` `/usage` `/context` `/compact` `/summarize` `/budget` `/goal` |
| **文件/代码** | `/diff` `/review` `/apply` `/reject` `/undo` `/rewind` `/checkpoint` `/lsp` `/init` |
| **扩展生态** | `/mcp` `/agents` `/skills` `/teams` `/kb` `/hooks` `/memory` `/todo` `/add-dir` |
| **系统** | `/help` `/doctor` `/keys` `/config` `/status` `/permissions` `/security` `/lang` `/update` `/bug` `/exit` |

> 桌面端与 TUI 共享同一套斜杠命令（slashui 层）；未知命令自动转发后端 `/api/slash`。

## iBot 常驻智能体群

iCode 内置一个常驻 bot 群——像微信群一样 @ 派活、任务自动流转、结果汇总汇报。
你把任务交给主 bot ★lead，它负责拆解并 @ 委派成员（coder 写码、reviewer 评审），
汇总结果自动回到你的界面。

### 内置阵容

| Bot | 职责 | 说明 |
|-----|------|------|
| ★lead | 主 bot | 接活、拆解、派工、收汇总、汇报 |
| coder | 编码 | 在独立 worktree 里写码，产出提交到专属分支 |
| reviewer | 评审 | 审查 coder 的产出，给出结论 |

### 三端入口

- **TUI**：`/bots`（群状态）、`/bots tell <任务>`（派活给主 bot）、`/bots create <一句话描述>`（AI 帮建新 bot）、`/bots approve|deny`（审批工具调用）等 18 个子命令（`/help` 查全表）
- **桌面端**：Bots 页——派活、审批队列、主 bot 汇报卡、AI 帮建
- **HTTP API**：`GET /api/bots`（群状态 + 最近汇报）、`POST /api/bots/tell|create|approve|deny` 等

### 自定义 bot

在 `~/.icode/ibots/<名字>.md`（全局）或项目内 `.icode/ibots/<名字>.md` 放一个
Markdown 文件：frontmatter 声明参数，正文就是系统提示词。文件名即 bot 名。

```markdown
---
description: 专门写单元测试的 bot
model: deepseek/deepseek-chat     # 空 = 继承主会话模型
tools: [read_file, write_file, edit_file, bash]  # 空 = 全部工具
max_rounds: 8                    # 单轮工具循环上限
daily_token_budget: 1000000      # 日预算，防失控
memory: project                  # user | project | local，跨会话记忆
isolation: worktree              # 独立 git 工作区干活
wake_keywords: [测试, 单测]       # /bots wake 关键词唤醒
---
你是测试工程师，收到任务后为指定代码补充表驱动单元测试……
```

> 也可以直接 `/bots create 一句话描述`，让 AI 替你生成这个文件并入群。

### 安全护栏

- **日预算**：每个文件 bot 默认每日 100 万 token，超了自动停
- **审批**：bot 的工具调用走与主会话同款权限审批（TUI `/bots approve|deny`、桌面审批队列）
- **隔离**：`isolation: worktree` 的 bot 在独立 git worktree 里改代码，产出在专属分支，不污染工作区
- **并发**：群内最多 3 个 bot 同时干活，事件循环带 panic 恢复

## 权限模式

| 模式 | 说明 |
|------|------|
| **Plan（计划）** | 只读调研，不允许写文件和执行命令 |
| **Agent（代理）** | 每次工具调用需人工确认（A=允许，D=拒绝，S=本会话全允许） |
| **Auto（智能）** | 分类器自动放行安全操作，敏感操作仍询问 |
| **YOLO（全自动）** | 在配置范围内自动执行，危险命令仍拦截 |

可在 `~/.icode/config.yaml` 与 `hooks.yaml` 中定制审批规则；连续拦截自动降级回手动模式。

## MCP 集成

支持 stdio 和 SSE 两种传输协议，连接任意 MCP 服务器扩展工具能力。

```yaml
# ~/.icode/config.yaml
mcp:
  - name: filesystem
    type: stdio
    command: npx
    args: ["-y", "@modelcontextprotocol/server-filesystem", "/项目路径"]
    enabled: true
```

```bash
icode config add-mcp --name my-server --command npx --args "-y @modelcontextprotocol/server-filesystem /path"
icode config list-mcp
icode config remove-mcp --name my-server
```

MCP 工具自动以 `mcp_<服务器名>_<工具名>` 注入引擎，对话中直接可用；WorkBuddy 用户自动桥接 `~/.workbuddy/mcp.json`。

## 安装方式

### 包管理器
```bash
# npm —— 跨平台启动器，自动拉取匹配系统的预编译二进制
npm install -g icode

# Homebrew（macOS / Linux）
brew install ponygates/tap/icode

# Scoop（Windows）
scoop bucket add icode https://github.com/ponygates/icode
scoop install icode

# WinGet（Windows）
winget install PonyGates.iCode
```

### 一行安装（Linux / macOS）
```bash
curl -fsSL https://raw.githubusercontent.com/ponygates/icode/master/install.sh | bash
```

> 各渠道均从同一份发布产物 `checksums.txt` 取 sha256 校验；npm/winget 清单由
> `scripts/gen_npm_packages.sh`、`scripts/gen_winget_manifest.sh` 在发布时生成，
> Homebrew/Scoop 清单见 `scripts/homebrew/icode.rb`、`scripts/scoop/icode.json`。

### 源码编译
```bash
go install github.com/ponygates/icode@latest
```

### 预编译二进制
从 [GitHub Releases](https://github.com/ponygates/icode/releases) 下载（CLI 覆盖 win/linux/darwin/freebsd amd64+arm64，桌面版为各平台原生构建）。

> **发布签名状态：** 每个发布产物都带有 `checksums.txt` 中的 sha256 校验值，但
> minisign 发布密钥尚未配置（二进制内置的公钥仍为占位值），因此 `icode upgrade`
> 默认 **fail closed**——拒绝安装无法通过签名验证的产物。签名启用前请手动更新：
> 下载新二进制，用 `checksums.txt` 核对 sha256 后替换旧文件。开发构建可用
> `ICODE_UPDATE_ALLOW_UNSIGNED=1` 显式降级为仅校验 sha256（会打印安全警告）。
> `icode doctor` 会显示当前签名状态。

## 开发参与

```bash
# 构建全部
go build ./... && go vet ./... && go test ./...

# 完整二进制（CLI + 桌面合一）
build.bat                    # Windows：前端 + Go 一键构建
build.bat --cli              # 仅 CLI（不含嵌入前端）

# 无界面纯 CLI（跨平台交叉编译，无 CGO）
CGO_ENABLED=0 go build -tags nogui -o icode .

# 桌面前端
cd desktop && npm install && npm run dev
npx tsc --noEmit && npm test # 类型检查 + 单测

# VS Code 扩展
cd vscode && npm run compile
```

## 路线图

- [x] **0.1.0 基线**：多模型接入、缓存优先优化、38 工具、三端体验、安全隐私、技能/MCP/RAG 生态（历史 53 个版本的整合，详见 [CHANGELOG](CHANGELOG.md)）
- [x] **0.1.3 后端加固**：CSRF/同源防护、fetch SSRF 拦截、文件工具目录沙箱、配置/工具注册表加锁、API Key 脱敏、提权端点 Bearer token（均已在 CHANGELOG v0.1.3 记录）
- [x] **0.2.0 能力补齐**：PDF 文档输入（Anthropic 原生 document block）、模型主动进入计划模式、FTS5 会话检索、后台任务资源上限、多语言符号索引（Python/Rust/Java/Kotlin/C#）
- [x] **0.3.x 安全与可验证性**：bash 的操作系统级沙箱（Windows AppContainer / Linux bubblewrap / macOS sandbox-exec）、工作区授权可见可撤销、`icode eval` 任务级评测、`icode audit` 本地审计、域名级网络策略
- [x] **0.3.5 隔离正确性**：子代理执行根走上下文、worktree 成为真实执行根、工具失败回灌、模型 Git 进程锚定并禁用仓库内可执行配置
- [x] **0.3.6 交互式浏览器**：`browser` 工具升级为 CDP 可交互（打开/点击/输入/滚动/等待/截图），会话按对话复用，私有临时 profile，默认拒绝 loopback
- [x] **0.3.7 进程兜底与设置页拆分**：浏览器进程树用 Windows Job Object / Unix 进程组兜底（iCode 被强杀也不会留下孤儿浏览器），1,828 行设置页拆成壳 + 10 个模块
- [x] **0.3.8 四项功能修复**：语言服务器生命周期（不再被启动上下文杀掉，死了立即失败而不是等 30 秒）、桌面空闲超时替代整轮上限、删除会话清权限、快照跳过依赖目录
- [x] **0.3.9 数据库连接参数**：DSN 改用驱动真正识别的 `_pragma=`，`busy_timeout`/`foreign_keys` 从「从未生效」变成每条连接都生效（CLI 与桌面同开数据库不再一写就 `database is locked`）
- [x] **0.4.0 会话搜索提速**：加 `idx_messages_timestamp` 让子串搜索边扫边停、FTS 改为按时间倒序（不再为每条命中算 bm25）、通配符按字面处理、搜索走独立只读连接并设 5 秒上限（5 万条库上 5 个查询 30.2 秒 → 63 毫秒）
- [x] **0.4.1 定时任务内存与关闭**：新增 `Engine.ForgetSession` 回收每个会话的上下文副本（定时任务每次触发都新建会话，是这台机器上唯一会无限增长的地方）；`Scheduler.Stop` 改为有界等待，运行随生命周期 ctx 取消（此前关窗口最多会空等一轮任务跑完的 10 分钟）；跑完删除临时会话；清空对话后引擎不再残留旧历史
- [x] **0.4.2 CLI 表格折行**：单元格超宽改为折行而不是截断（此前长说明会被省略号吃掉半句）、列宽改为 water-filling 分配、对齐标记生效、省略首尾管道的表格可识别、单元格内链接只显示 label、`<br>` 变换行；顺带修掉中文段落被插入多余空格与列表续行顶格
- [x] **0.4.3 MCP 补全**：SSE 传输从「完全不可用」修好（连接判断错用了 stdio 才有的字段，且握手顺序与规范相反）；新增 Streamable HTTP 传输并在地址填错类型时自动识别；`tools/resources/prompts` 列表跟随分页游标；应答服务端发起的 `ping` / `roots/list`（其余明确回 -32601）；工具结果里的图片与文件不再静默丢弃；服务器的 `instructions` 注入系统提示
- [x] **0.5.0 可靠性与发布信任**：minisign 发布签名闭环（公钥内置 + CI 拒发未签名产物）；五维深度审查修复（引擎回合并发/缓存计量/流中断续传/rolling merge/看门狗 panic）；Linux Landlock+seccomp 零依赖沙箱回退；远程技能 provenance 审计链；评测门禁三件套（evals nightly + 4 fuzz target + 6 bench 基准）；会话漫游 MVP（CLI 与桌面接管同一会话）；port 多实例注册表；BudgetGuard 贯穿四条派发路径
- [ ] **长期**：ChatPage 进一步拆分、跨端后台任务接续、更多国内厂商实时接入、技能市场社区化

## 许可证

Apache-2.0 © 2025 iCode Contributors
