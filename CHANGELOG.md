# 更新日志

> **版本说明**：v0.1.0 是一次**版本归零与结构整理**——将历史迭代（v0.2.x–v0.53.x）的全部成果整合为统一的 0.1.0 功能基线。完整的历史版本记录见 [docs/archive/CHANGELOG_HISTORY.md](docs/archive/CHANGELOG_HISTORY.md)，历次对标审查与差距分析见 [docs/archive/](docs/archive/)。

## v0.5.3 — AI 帮建 bot：一句话生成定义并入群 (2026-12-14)

> 对标 X 的 Custom Groks：不需要懂 frontmatter，也能拥有专属 bot。一句自然语言描述（TUI `/bots create`、桌面「AI 帮建」条、API `POST /api/bots/create`）→ 主模型一轮生成完整定义文件 → 校验、落盘、复核、入群；全程不碰用户已有文件。

### 一、agent 层（`internal/core/agent/ibot_create.go`）
- **`CreateBot(ctx, desc, dir)`**：描述校验（非空、≤2000 字）→ 生成器子代理 `ibot-forge`（`Tools` 显式占位换空工具集——空名单=全部工具，生成只该调一次模型、不该碰文件系统；`MaxRounds` 1、`MaxTokens` 4096、独立会话 `ibot:forge`）→ 剥代码围栏（`extractForgeDoc`）→ 解析 frontmatter `name`（`forgeBotName`：小写归一、`botNameRe` 校验、2~24 长度上限）→ 写入 bot 目录（`dir` 空时默认 `~/.icode/ibots`）→ `loadBotFile` 复核（坏文件当即删——是刚生成的产物，不是用户数据）→ `AddBot` 入群。
- **forgeSystemPrompt** 钉死输出格式：只给文件内容、无围栏、`name` 必填、按需选填（identity/wake_keywords/tools 白名单/schedule 等）、工具选择原则（只读分析/写代码配 worktree/定时配预算）。
- **安全边界**：同名文件已存在直接报错、绝不覆盖用户手写定义（删除/覆盖必经同意）；`name` 经校验防路径穿越；生成器无工具、只调一次模型。

### 二、server（`internal/server/handlers_bots.go`）
- **`POST /api/bots/create {"description"}`** → `{ok, bot, path}`：3 分钟超时（慢模型留余量）；错误分类映射——描述空 400、同名文件冲突 409（响应含 `path` 便于提示）、生成内容无合法 `name` 502。
- 测试基建增强：`newSecurityTestServer` 拆出 `newSecurityTestServerWithProvider`（可注入 scripted provider 回放生成结果）；`fakeRegistry.p` 放宽为 `types.Provider` 接口。

### 三、TUI（`internal/tui/slash_cmd_bots.go`）
- **`/bots create <一句话描述>`**：异步 goroutine 执行（LLM 生成动辄几十秒，不卡 UI 线程；`t.add` 线程安全）——先回「⏳ 正在用主模型生成」回执，完成后追加「✓ @名字 已建好并入群 + 定义路径 + 派活/移除提示」；3 分钟超时。命令头注释与 `/bots` 用法串同步更新。
- 测试基建：`newBotsTUI` 拆出 `newBotsTUIWithRunner`（可注入 forge-aware fake runner）。

### 四、桌面（`desktop/src/pages/BotsPage.tsx`）
- **「AI 帮建」条**：Sparkles 图标 + 描述输入框 + 生成按钮，插在入群条之下；生成中 Loader2 旋转、按钮与输入禁用，**页面其余部分照常可用**（独立 `creating` 态 + 独立 fetch，不占共享 `busy`——共享 busy 会把整页按钮冻结几十秒）。
- 成功回执点名新 bot（`bots.created`）、失败原样透出后端 error（`bots.createFailed`，同名冲突等可读）；草稿失败保留、成功清空。
- 三语 i18n（en/zh-CN/zh-TW）新增 7 key（create/createTitle/createPlaceholder/creating/created/createFailed）。

### 五、验证
- agent：`ibot_create_test.go` 7 条——HappyPath（定义落盘+入群+复核）、剥代码围栏、同名文件拒绝覆盖、6 类垃圾输入拒绝（断言无残留文件）、描述校验（空/超长）、同名 bot 已在群里、`extractForgeDoc` 纯函数表驱动。
- server：`handlers_bots_create_test.go` 3 条——参数校验 400、模型回话不是定义（默认 fakeProvider 的问候语）→ 502、scripted 生成 → 200 入群 + 文件落盘隔离 HOME + 阵容可见。
- TUI：`slash_cmd_bots_test.go` 新增 2 条——create 异步生成入群（HOME 隔离 + 轮询回执 + 文件落盘 + 面板可见）、缺参数用法提示。
- 桌面：`BotsPage.test.tsx` 新增 3 条——create POST body + 成功回执点名 + 输入清空、后端 error 透出 + 草稿保留、空描述按钮禁用；`stubApi` 支持按路径覆写 POST 响应。
- `go test ./...` 全绿；`go vet` 通过；`tsc --noEmit` 通过；`vitest run` 27 文件 293 条全绿。

## v0.5.2 — iBot 群组协作：M5-M7 常驻升级 + 微信群式单群三端接线 (2026-12-13)

> v0.5.1 把常驻 iBot「接通了」——能跑、能记、能审批。本版让它们真正像一个团队：每个 bot 拥有与主助手同源的态势上下文（M5）、能被文件变更唤醒（M6）、遇到只有你能决定的事会挂起回来问（M7）；所有 bot 住在一个「微信群」里——任务只派给主 bot（tell）、主 bot 可换（leader）、成员可进出（add/remove），TUI / API / 桌面三端一致。另附桌面版真实图标资产与面板健壮性打磨。

### 群组三端接线：tell 派活 / leader 换主 / add-remove 出入群 (2026-12-13)

> 单群模型此前只在引擎侧就位（`group.json`、`SetLeader`、`AddBot`/`RemoveBot`），TUI 只认只读面板、server 没有 HTTP 入口、桌面更是什么都不知道。本条目把「微信群式 iBot 群」接到三端：任务只派给主 bot，主 bot 可换，成员可进出——操作便捷性对标微信群里 @群主。

#### 一、引擎与 API
- **`TellLeader(content)`**（`agent/ibot_group.go`）：`Leader()` + `SendTo` 包装——把用户任务交给当前主 bot；群空时报「群里还没有 bot」。TUI/API/桌面三端共用这一个入口，语义归群文件。
- **`GroupStatePath()`**（`agent/ibot_group.go`）：暴露默认群状态路径，供引擎接线读取。
- **引擎接线**（`conversation/engine_tools.go`）：`getAgentRunner` 在 `RegisterFiles`/`RegisterDefaults` 之前 `LoadGroupState(DefaultGroupStatePath())`——disabled 名单必须先于注册就位，被移除的 bot 启动不再注册；坏文件/缺文件容错不挡启动。
- **server 四端点**（`server/handlers_bots.go`）：`POST /api/bots/tell {"message"}`（派给主 bot，返回 `{ok,leader}`）、`POST /api/bots/leader {"name"}`（换主）、`POST /api/bots/add {"source"}`（bot 名或 .md 路径入群，返回 `{ok,bot}`）、`POST /api/bots/{name}/remove`（移群，定义文件保留）。`GET /api/bots` 响应新增 `leader` 字段。
- **错误映射扩展**：`writeBotActionError` 覆盖「不在群里」404、「已在群里」409、「是主 bot」409——消息文案即 API 错误分类依据。

#### 二、TUI
- **`/bots tell <任务>`**：派给主 bot（★ 标记），群空/无主时报错；**`/bots leader [名字]`** 查看或换主；**`/bots add <名或.md>`** 入群；**`/bots remove <名字>`** 移群。
- 面板渲染：主 bot 名前缀 ★，尾部 dim 提示「主 bot ★X 负责派活收汇总——直接 /bots tell <任务>；换主：/bots leader <名字>」。

#### 三、桌面
- **派活条（主入口）**：Crown 图标 + 输入框（placeholder 点名主 bot ★名字）+ 发送按钮 → `POST /api/bots/tell`；无主时禁用并提示先入群。
- **卡片操作**：主 bot 名旁 ★ 星标（title 说明职责）；非主卡新增「设为主 bot」（Crown）与「移出群」（UserMinus，带 confirm）按钮；主 bot 卡不显示这两个按钮（主 bot 不可移）。
- **入群条**：UserPlus + 输入框（bot 名或 .md 路径）→ `POST /api/bots/add`。
- 旧后端无 `leader` 字段容忍：不渲染 ★、派活按钮禁用、其余功能不受影响。三语 i18n（en/zh-CN/zh-TW）同步 13 个新 key。

#### 四、验证
- server：新增 `handlers_bots_group_test.go` 4 条（均 `isolateHome`——引擎会读真实 `~/.icode/ibots/group.json`，不隔离会污染）：tell 默认主/换主后/空消息 400/未知 404；add-remove 回路（移主 bot 409、定义文件保留）；移除主 bot 候选后回退；群状态跨实例持久（重载后 leader 仍是 coder）。
- TUI：`slash_cmd_bots_test.go` 新增 4 条——tell（默认 ★lead、换主 coder、bus History 验证 To）、leader 查看/未知报错、面板 ★ 标记与 dim 提示、remove-add 回路（取最后一条面板消息断言，回执含名字不能 grep 全部）。
- 桌面：`BotsPage.test.tsx` 新增 8 条——★ 星标与 makeLeader/remove 按钮只出现在非主卡、tell POST body、leader POST body、remove confirm + POST、取消 confirm 不发请求、add POST body、旧后端无 leader 字段容忍（★ 不渲染、派活禁用）。
- `go test ./...` 全绿；`go vet` 通过；`tsc --noEmit` 通过；`vitest run` 27 文件 290 条全绿。

### M7 问答卡：常驻 bot 能回来问你 (2026-12-12)

> 此前常驻 bot 遇到只有用户能决定的事（哪个目录、哪种方案、要不要继续）只能硬猜或原地结束：`ask_user_question` 在常驻轮次里没有交互器，只会退化成一句"环境不支持"，自定义 bot 文件的 `tools` 名单还常常把它过滤掉。本条目把这条回路补齐——bot 可以挂起等人拍板，答案原样回到模型手里。

#### 一、能力
- **管理器级问答回路**（`agent/ibot_ask.go`，新增）：`AskUser(ctx, bot, question, options)` 登记一条待答问题并阻塞到用户作答、超时或本轮取消；`AnswerQuestion(id, index)`（0 基下标）、`PendingQuestions()`、`SetQuestionWait`、`SetQuestionHook`。只认已注册 bot，选项上限 9 个（与 `tool.AskUserTool` 一致）。
- **常驻轮次注入交互器**（`agent/ibot.go`）：`IBot.run` 用 `tool.WithAskUser` 给本轮 ctx 装上 asker，并把"向用户提问：…"记进本轮活动。`askCtx` 固定为本轮 ctx——interrupt 取消本轮时，等待中的提问随之作废，bot 不会挂着问题空等。
- **常驻轮次强制保留提问工具**（`agent/runner.go`）：`filterToolDefs(all, allowed, resident)` 在常驻轮次把 `ask_user_question` 加回工具集；一次性子代理不变（不许卡住主对话）。`tool.AskUserToolName` 抽成常量，消除硬编码。
- **resident 提示词交代怎么问**（`conversation/engine_prompt.go`）：`## ASKING THE USER` 写明"该问就问、调用会挂起本轮、没人回答时按最保守假设继续并在回报里写明"——不说的话模型只会硬猜或直接结束这一轮。
- **三端可答**：`GET /api/bots` 新增 `questions`（每个 bot 的状态里带 `questions` 计数）、新增 `POST /api/bots/answer {"id","index"}`（未知/已答 id → 404，越界 → 400）；TUI `/bots answer <#编号> <选项序号>`，面板顶部渲染"❓ 待回答 N 条"与编号选项；桌面 BotPanel 渲染问答卡并显示 bot 名与选项按钮。三语 i18n 同步。

#### 二、取舍
- **上限 30 分钟**（审批是 1 小时）：提问等的是"这一步往哪走"，挂一小时等于这一轮白跑；到点按"无人回答"返回错误，让 bot 用最保守假设继续并写明——比替用户做决定安全，也比挂死一整夜便宜。
- **超时/取消一律返回 -1 + 原因**，由 `tool.AskUserTool` 变成一条工具错误，模型据此继续；不替用户选默认项。
- **与审批回路共用语义但不共用权限**：问答只是把一道多选题交给用户，不碰 gate。

#### 三、验证
- 新增 `agent/ibot_ask_test.go`：回答放行 + 状态计数、越界/未知 id 被拒且不清场、超时与本轮取消收场、未注册 bot/空问题/空选项被拒、选项截断到 9、hook 触发、常驻轮次确实拿到 asker（`PICKED_1`，无 asker 会退化成 `NO_ASKER`）、`filterToolDefs` 常驻强制保留提问工具。
- 新增 `server/handlers_bots_ask_test.go`：`GET /api/bots` 带出待答问题并计入 coder 状态；未知 id 404、越界 400、缺 id 400；作答后等待中的轮次拿到下标且卡片消失。
- 新增 `tui/slash_cmd_bots_test.go` 用例：面板列出问题与编号选项；缺参数/未知编号/越界选项都有提示；短编号作答后答案到达等待中的轮次。
- 桌面 `BotsPage.test.tsx` 新增 4 条：问答卡渲染选项与徽标、点击选项 POST 正确 id+index、无问答时不渲染、旧后端不带 `questions` 字段时容忍。
- `go build ./...`、`go vet`（agent/server/tui/tool/conversation）通过；`go test ./internal/core/agent ./internal/core/tool ./internal/core/conversation ./internal/server ./internal/tui` 全绿；`gofmt -l` 对本次改动文件无输出；`npx tsc --noEmit` 通过；`npx vitest run` 27 个文件 283 条全绿。

### 单群花名册：resident 上下文带上群花名册 (2026-12-10)

> M6 收尾时发现 resident 上下文的 botName 参数只走到 `Runner`，宿主侧渲染函数还没接上（当时 `go build` 直接失败）。本条目补完这段链路：每个群成员都能看到「群里有谁、谁是主、怎么派活」。

#### 一、变更
- **`PromptAugmenter` 的 botName 打通**（`runner.go` / `engine_prompt.go`）：常驻轮次把 `workDir` 与 bot 自己的名字一起交给宿主渲染器；`Engine.residentPromptContext(workDir, botName)` 签名相应升级，编译恢复。
- **群花名册注入 resident 上下文**：项目规则之前追加 `BotManager.RosterSummary(self)`——按名列出成员、主 bot 标 `★ GROUP LEADER`（派活、收汇总、向你汇报）、给自己的行标 `(you)`，并写明委派方式（`@成员名 任务`）。空群不渲染；引擎未接入 bot 管理器时也不渲染。
- **`RosterSummary(self string)`**（`agent/ibot_group.go`，原 `RosterSummary()`）：命中名字的行标 `(you)`，空群返回 `""`。

#### 二、验证
- 新增 `engine_ibot_test.go` 用例：默认阵容下 resident 上下文含 `## SQUAD ROSTER`、GROUP LEADER 标记与 `coder (you)`；同行不误标其他 bot；未知 bot 名只渲染花名册、无 `(you)`。
- 新增 `agent/ibot_test.go` 用例：`RosterSummary` 列出全员并标主 bot 与自身；空群返回空串。
- `go build ./...` 通过；`go test ./internal/core/agent ./internal/core/conversation` 全绿；`gofmt -l` 对这些文件无输出。

### M6 文件变更唤醒 (2026-12-10)

> 设计文档「后续（未实现）」里的第一条落地：bot 终于能被「文件变了」唤醒，而不只是被消息、关键词或定时唤醒。默认阵容不订阅，零成本。

#### 一、能力
- **`file_watch` / `wakeup: file_changed` 两种写法**（`agent/ibot_registry.go`）：frontmatter 里既可以写扁平的 `file_watch: ["**/*.go", "go.mod"]`，也可以按设计文档第 1 层写 `wakeup: - event: file_changed / filter: "**/*.go"`；两者归一化后去重去空。写了未来事件（`bot_message` 等）的文件不会因此加载失败，只是静默忽略。
- **零依赖轮询监听器**（`agent/ibot_watch.go`，新增）：go.mod 与模块缓存里都没有 fsnotify，为一个可选且默认关闭的特性引 inotify/FSEvents/ReadDirectoryChangesW 封装会让所有用户承担供应链成本；唤醒本来就有 20 秒静默窗口，毫秒级事件精度对最终行为没有影响。
- **`**` glob 匹配器**（同文件，新增）：标准库的 `path.Match` 不支持 `**` 跨层通配，而 frontmatter 写的就是 `**/*.go`，所以自己实现一份——`**` 独占一段匹配任意多级（含零级），`*`/`?`/`[...]` 仍只在单段内生效；Windows 的反斜杠 pattern 与路径统一归一；坏 pattern 不 panic。
- **投递**：`From="file"` 的唤醒消息经 BotBus 进 bot 的 inbox，与 `user`/`schedule` 一样进「不回复发件人」名单——bot 的产出只走 `@名字` 路由或 `LastOutput`，文件不是发件人，不会回环。

#### 二、失控保护（对应设计文档「五、风险与约束」）
- **防自激**：`.git` / `node_modules` / `dist` / `build` / `target` / `vendor` / `.venv` / `__pycache__` 等构建产物与依赖缓存不入快照；`.icode` 整个排除——bot 自己的 worktree、定义、记忆都在里面，不排除则 worktree 里的 coder 每写一个文件就唤醒自己。bot 日志目录若落在项目根里，由 `EnableLog`/`SetLogDir` 补排除。
- **静默窗口 20 秒**：最后一次变更之后安静这么久才投递，一次 `go build` 的几百个变更只唤醒一轮；窗口内又来变更会重置计时。
- **每 bot 冷却 2 分钟**：同一 bot 两次文件唤醒的最小间隔；冷却时刻在投递之前落账，投递箱满导致丢弃时不会每个 tick 重试同一批变更。
- **复用既有预算**：`DailyTokenBudget`（预算耗尽只回一句提示，不调模型）+ `inboxCap`（满箱丢弃，计数暴露在总线上）。
- **快照上限 50 000 个文件**：超出即放弃本轮并保留旧基线——不完整的快照会把「没扫到的文件」误判成删除。
- **基线**：监听器首次扫描只建基线不投递，进程启动不会把仓库里现有的几千个文件当成变更。
- **opt-in**：没有任何 bot 订阅时 `StartFileWatch` 直接返回，连 goroutine 都不起；内置 lead/coder/reviewer 全部不订阅。

#### 三、接入点
- `BotDef` / `BotStatus` 新增 `FileWatch`（状态里 `file_watch,omitempty`，面板/API 可见谁订阅了）与 `FileWatchPrompt`。
- `BotManager` 新增 `StartFileWatch(root)` / `stopFileWatch()`；`StopAll` 现在同时停掉监听循环（有界等待，不会挂死退出路径）。`StartFileWatch` 会记住项目根，之后才注册的订阅 bot 由 `Register` 补起监听器——宿主先起监听再热加载插件 bot 时，订阅不会静默失效。
- `Engine.getAgentRunner` 在 `botManager.Start()` 之后调 `StartFileWatch(agentRunner.ProjectDir())`。
- `IBot.Reset` 现在同时清掉文件唤醒冷却（与关键词退避一致：新对话不该被旧冷却挡住）。

#### 四、验证
- 新增 `agent/ibot_watch_test.go`（24 个用例，全部通过）：`**` glob 语义与 Windows 分隔符、基线不投递、新建/修改/删除检测、噪声目录与额外排除目录、静默窗口（含窗口内新变更重置计时）、快照溢出、prompt 截断、两种 frontmatter 写法、只唤醒命中 filter 的 bot、未订阅与已停止的 bot 不被唤醒、冷却、文件唤醒不回环、无订阅时不启动、晚注册的订阅 bot 补起监听器、真实临时目录端到端、`StopAll` 真的停掉循环、状态暴露订阅。
- `go build ./...` 通过；`go test ./...` 全绿；`go test ./internal/core/agent/ -race` 通过；`gofmt -l` 对本轮文件无输出。

#### 五、未覆盖
- 只在临时目录 + 快周期下做了端到端验证，没有在真实大仓库里跑过 5 秒轮询的实际 CPU 开销。
- 变更归因不可用：一个没有 worktree 隔离的 bot 自己改的文件也会唤醒它自己（靠 2 分钟冷却兜底，不会烧成循环）。
- 监听器是项目根全量轮询，不支持在 frontmatter 里指定子目录缩小扫描范围（filter 只影响投递，不影响扫描）。

### 桌面版图标与 iBot 面板打磨 (2026-12-10)

> （写作时 `version.go` 尚为 0.5.1、本轮不单独改版本号；该批改动随 v0.5.2 一并发布。）

#### 一、全新的应用图标（此前图标链路其实没有接通）
- **新图标源文件** `desktop/assets/icon.svg`（1024×1024，手写 SVG）：靛蓝渐变圆角方块 + 终端窗口卡片 + 四行彩色代码 + 提示符 + AI 星芒 + 右下角梅花徽标（与应用内 `PlumBlossom` 品牌呼应）。已在 1024/256/16 像素下实际渲染核对，小尺寸仍可辨识。
- **图标此前完全没接上**：`desktop/assets/icon.png` 无任何引用；`index.html` 无 favicon；托盘图标是运行时绘制的 64×64 蓝色 "i"；`WindowOptions` 没有 `IconId`；仓库里没有 `.syso`。本轮把整条链路补齐：
  - `rsrc_windows_amd64.syso`（`windres` 由 `desktop/assets/icon.rc` 生成）→ `icode.exe` / `icode-desktop.exe` 的可执行文件图标。
  - `webview2.WindowOptions.IconId = 1` → 原生窗口标题栏 / 任务栏 / Alt+Tab 图标。
  - `cmd/assets/icode.ico`（多尺寸 256/128/64/48/32/24/16）与 `cmd/assets/icode-icon-256.png` 经 `//go:embed` 注入 → Windows 托盘用 ICO、macOS / Linux 托盘用 PNG。
  - `index.html` 增加 SVG + PNG 两个 favicon → macOS / Linux 的「用默认浏览器打开」不再显示空白页图标。
  - 删除运行时绘制的 `drawIcodeImage()`（`cmd/desktop_common.go`）及其 `image`/`image/color`/`image/draw` 依赖，图标不再有两套实现。
- **可复现**：`scripts/generate-icons.ps1` 一键从 SVG 重新生成全部 PNG / ICO / `.syso`（`-SkipWindowsResource` 可在没有 windres 的机器上只更新图片）。
- **验证**：`cmd/icon_asset_test.go` 校验内嵌 PNG 为 256×256 且带透明像素、ICO 目录头与各条目偏移合法；实际构建两个可执行文件并用 `ExtractAssociatedIcon` 取出图标肉眼核对。

#### 二、iBot 面板健壮性
- **后端不可达不再伪装成「小队为空」**：`load` 失败（含非 2xx）现在显示错误条 + 原因 + 「重试」按钮，而不是静默保留旧快照。
- **首帧加载态**：首次快照返回前显示加载占位，避免空白页被误读成「没有 bot」。
- **隐藏标签页停止轮询**：窗口最小化 / 切走时不再发 2s 快照与 1.5s 对话轮询，回到前台立即补一次刷新。
- **对话轮询并发保护**：每个 bot 同时只允许一个 transcript 请求，避免慢后端下两次响应乱序覆盖。
- **打开对话只发一次请求**：把 `loadTranscript` 从 state updater 里移出（StrictMode 下会跑两次），统一交给轮询 effect。
- **已停止的 bot 也能「新对话」**：后端只在 `working` 时拒绝 reset，界面原先只对 `idle` 显示按钮。
- **无障碍与反馈**：图标按钮补 `aria-label` 与 `className="interactive"`（悬停/按压反馈）；三语新增 `bots.loading / loadFailed / retry / send`。
- **测试**：`BotsPage.test.tsx` 由 13 个增至 19 个用例（加载态、错误条与重试、非 2xx、隐藏页轮询、停止态 reset、打开对话只发一次请求）；前端全套 279 个用例通过，`tsc --noEmit` 与 Vite 生产构建通过，`go build ./...` 与 `go test ./...` 全绿。

#### 三、未覆盖
- 托盘图标与窗口图标已通过资源/字节层面验证，但未在真实运行的桌面进程里截图核对通知区显示效果。

### M5：与主助手同等的态势上下文、可回放轮次、可中断/新对话 (2026-12-09)

> 本版把常驻 iBot 从「能跑、能记、能审批」推进到 QBot 式体验：bot 每轮看到与主对话同源的项目规则/环境事实/技能索引/MCP 说明/偏好；桌面与 CLI 能回放每轮、看实时步骤、只中断当前轮或清空记忆开新对话。

#### 一、常驻态势上下文（仅 iBot，不污染一次性子代理）
- **`Runner.PromptAugmenter` + `WithResidentContext`**：`runner.go` 只在 resident 标记存在时追加宿主上下文；Task/团队等一次性子代理仍保持窄提示词。
- **`Engine.residentPromptContext`**：执行目录、项目分析、环境事实（OS/Shell/cwd/日期/git）、项目记忆、技能索引、MCP 说明、偏好记忆，与主助手同源；闭包读取实时引擎状态，后加载的技能/MCP 也能进入下一轮。
- **测试**：resident 轮次包含执行目录与宿主上下文，一次性轮次不包含。

#### 二、可回放轮次 + 实时活动
- **`BotTurn`**：每轮记录 from/type/input/output/activity/status/tokens/started/ended；`BotStatus` 新增 `current/queued/model`。
- **实时步骤**：复用工具进度回调，把「调用模型 / 工具执行 / 等待审批」写入当前轮 activity（ANSI 清洗，最多 24 行，避免刷屏）。
- **状态分类**：`done | error | interrupted | budget`；中断保留已产出的部分输出，不再把 `context canceled` 当错误广播。
- **持久化回放**：启动/重启时从既有 JSONL 日志重建最近 20 轮（仅消息对，活动为运行时信息）；无日志时纯内存。

#### 三、按 bot 中断与新对话
- **`POST /api/bots/{name}/interrupt`**：只取消该 bot 当前轮的 child context，事件循环继续待命；重复/空闲中断返回 409，未知 bot 404。
- **`POST /api/bots/{name}/reset`**：仅空闲时允许；清空跨轮记忆、轮次记录、关键词退避与 JSONL 日志，等价「新对话」。
- **`GET /api/bots/{name}/transcript`**：返回可回放轮次；bot 名做空名/斜杠校验。

#### 四、三端可见
- **桌面 BotsPage**：卡片显示实时步骤、排队数、模型；新增对话记录面板（输入/步骤/输出/状态/tokens）、中断按钮（工作中）与重置按钮（空闲，二次确认）；三语 i18n。
- **TUI**：`/bots interrupt <名字>`、`/bots reset <名字>`、`/bots transcript <名字>`；状态表增加当前步骤、排队与模型。
- **测试**：Go 新增/更新 agent、conversation、server、tui 用例；前端 `BotsPage.test.tsx` 4 个新用例，全套 273 个通过；`tsc --noEmit` 与 Vite 生产构建通过。

#### 五、仍未覆盖
- 文件变更事件唤醒（设计文档第 1 层 `event: file_changed`）尚未落地；当前唤醒仍为关键词/定时/总线/用户直发。该项需要文件监听与去抖策略，单独立项更稳妥。

## v0.5.1 — iBot 常驻化接通：独立会话、审批回路、沙箱故障可见 (2026-12-07)

> 本版主线：第九轮审查速赢整改（会话并发锁/不可信内容围栏/环境上下文）+ iBot 多 bot 协同四阶段（M1 常驻协同 / M2 围栏·API·桌面 / M3 DAG·定时·市场 / M4 常驻化接通）。

### 一、引擎三层防护（第九轮速赢 C/D/E）
- **会话内并发锁**（`4cb10b6`）：同会话二次 Send 返回 `ErrSessionBusy`（HTTP 409），`sync.Once` 释放覆盖全部 6 个 early-exit 路径；跨会话并发不受影响。
- **不可信内容围栏**（`4cb10b6`，传输层方案）：工具输出送模型前幂等包裹 `<untrusted_content>` + system prompt 声明 UNTRUSTED CONTENT；持久化/UI/摘要保持原文，resume 自动重获防护；覆盖主链路与两处截断恢复路径。
- **环境上下文注入**（`4cb10b6`）：OS/Shell/cwd/日期/git 标记注入系统提示，模型不再对运行环境做错误假设；只注入日期不注入时刻（缓存复用下防过期）。

### 二、iBot 多 bot 协同 M1 + M2（`a128583` + M2 三笔）
- **三层数据模型**：BotDef（内嵌 AgentDef + Identity + WakeKeywords）/ BotStatus / BotMessage。
- **BotBus 内存总线**：注册投递、inboxCap=16 满箱丢弃计数、historyCap=256 环形历史。
- **IBot 常驻事件循环**：panic 恢复保命、token/轮次统计、`@name 内容` 行路由转发；**result 类消息不触发被动回环**——防 A↔B ping-pong 死循环（主动 @路由不受限）。
- **首发阵容**：lead（分解派工）/ coder（worktree 隔离）/ reviewer（只读工具集），复用 Task 子代理执行器与预算守卫。
- **M2 子代理围栏补齐**：untrusted 抽为共享叶包，runner 送模型前包裹工具输出 + system prompt 声明——Task/团队/iBot 全部派发路径与主引擎同款防护。
- **M2 `/api/bots` 四端点**：GET 状态（快照+历史+dropped）/ POST message|wake|stop（token 门控）；Engine.Bots() 懒物化，CLI-only 进程零开销。
- **M2 桌面 BotPanel**：`/bots` 路由小队卡片/直发/广播/协同时间线，2s 轮询，三语 i18n。
- 单测 16 个（agent 8 + server 8 + untrusted 4），含三 bot 协同流与 lead 端到端。

### 三、iBot M3：计划 DAG + 定时唤醒 + bot 市场
- **团队计划 DAG 化**（`89342e7`）：leader 分解提示升级为 `STEP: id | MEMBER: name | TASK: ... | AFTER: ids` 格式；解析后拓扑分层执行——依赖步骤的产出注入下游 prompt、同层并行受 maxTeamParallel=3 限制、环检测（成环退化为全并行并记录错误）、幻觉 AFTER id 忽略、reviewer 黑板语义保留；旧格式计划零改动走原并行路径（无回归），team_dag 9 测试。
- **定时唤醒**（`db40eb5`）：BotDef.Schedule 复用 scheduler 包格式（`every:30m`/`daily:09:00`），经导出的 `scheduler.NextRunAfter` 解析——不引 cron 库；every 间隔 <1 分钟抬到 1 分钟（失控保护），daily 定点不受影响；Manager tick 循环（默认 20s，可注入）投递 From="schedule" 唤醒消息，无效 schedule 永不触发也不阻断注册；BotStatus 新增 Schedule/NextWake；StopAll 有界停循环（3s 宽限）；8 测试。
- **bot 市场 / 用户自定义 bot**（`a9e80ea`）：`~/.icode/ibots/*.md` + `<proj>/.icode/ibots/*.md` + 插件目录（`plugins.SubDirs("ibots")`）三级加载，后目录覆盖；frontmatter 含 identity/wake_keywords/schedule/schedule_prompt；bot 名必须匹配 @路由 pattern；文件 bot 先于内置阵容注册（同名用户定义胜出）；坏文件静默跳过不阻断小队；7 测试。
- **TUI `/bots` 命令族**（`3f2af75`）：CLI 端 iBot 管理落地——`/bots` 小队状态表（状态/轮次/token/下次唤醒倒计时/最近总线消息/dropped 警示）、`/bots send <名> <消息>` 直发、`/bots wake <提示词>` 唤醒词广播、`/bots stop` 停止；Callback 新增 `BotManager()`（与 `/api/bots` 共享同一懒物化管理器）；三语 i18n + 补全 + /help 自动收录；7 测试。

### 四、开源信任基建与多端收尾
- SECURITY.md / CONTRIBUTING.md / GitHub issue 模板（禁空白 issue）（`fc704a3`）。
- TUI：Esc 中断延迟 130ms→80ms、IME 桥接 ConPTY 验收工具（`063a477`）。
- 桌面：ChatPage 四拆 + PermissionDialog + stores persistence + i18n 三语（`ea9ce91`）；tsc + vitest 260 测试全绿。
- Windows 气球通知经 executil 启动，CREATE_NO_WINDOW 防止抢前台焦点（`1fd7733`）。

### 五、iBot 常驻化（M4）：从「有骨架」到「链路真的通」

> 审查结论：M1–M3 把数据模型、总线、定时、市场都搭好了，但常驻链路上有 6 个断点，导致 bot 实际跑不起来或跑了没人知道。这一批逐条接通，对标 Qoder QBot / Grok Bot 的「常驻 + 可打断 + 可审批 + 有预算」。

| 断点 | 之前 | 现在 |
|---|---|---|
| 无状态 | 每条消息都是全新一轮，bot 不记得上一条 | 独立会话 `ibot:<name>` + 滚动记忆（6 轮 / 24k 字）+ 可选 JSONL 落盘 `~/.icode/ibot-logs/<name>.jsonl` |
| coder/reviewer 链路断 | coder 跑完即丢 worktree，reviewer 回到主仓库审不到改动 | coder 跨轮持有 worktree（分支 `icode/ibot-<name>-<ts>`），`BotMessage.WorkDir` 把执行目录带给下游 → reviewer 进 coder 的 worktree 审查 |
| 主对话不唤醒 | 只能去 `/bots` 页手动广播 | `Send` 里按唤醒词自动唤醒，流首帧提示「已唤醒 iBot: …」；`/` 开头的斜杠命令不触发；同一关键词 5 分钟内不重复唤醒 |
| 权限串会话 / 无审批通道 | bot 沿用主对话最后一次盖章的会话；Auto 模式下 Write/Execute 一律硬拒 | 审批挂起等用户裁决（1 小时超时按拒绝）：`/bots approve|always|deny <短id>`、桌面 `/bots` 页审批卡片、`POST /api/bots/approve`；批准后清零该会话的拦截计数 |
| stop 单行道 | `/bots stop` 之后无法恢复 | `RestartAll`：重建已停止的 bot，保留记忆、预算计数与 worktree |
| 结果不送达 | bot 完成后静默 | 完成回调 → TUI 通知栏（✓ 完成 / 出错 / ⏸ 预算用尽 + 首行产出） |

- **护栏**：每日 token 预算（内置 lead/reviewer 300k、coder 600k，文件 bot 缺省 1,000,000，`daily_token_budget` 可调，按本地日滚动）；转发跳数上限 12；自路由丢弃；`@name 内容` 路由放宽（行首空白、列表项、中英文冒号）。
- **子代理被拒轮次不再被裁剪**：`tokenopt/snip` 的「整轮全 Denied 即删」会让子代理看不到拒绝原因、原样重试到被守卫掐掉——现在日志副本清掉 `Denied` 标志后再送优化器，拒绝文案对模型可见。
- **`finalizeWorktree` 泄漏**：导出 diff 成功后 worktree 从未释放，现在 `Discard()`（bot 自己持有的 worktree 不受影响）。
- **桌面 `BotsPage`**：待审批角标与审批卡片（批准 / 本会话不再问 / 拒绝）、重启小队按钮、卡片显示定时与下次唤醒（已到期高亮）、今日预算、分支、等待审批数；三语 i18n。
- **状态与 API**：`BotStatus` 新增 `session/work_dir/branch/pending/tokens_today/daily_budget`；`GET /api/bots` 响应新增顶层 `pending`；新增 `POST /api/bots/start`、`POST /api/bots/approve`。
- **测试**：新增 Go 22 个（agent 13 + checkpoint 3 + server 3 + conversation 1 + tui 2）、前端 9 个（`BotsPage.test.tsx`）。
- **`checkpoint.CleanupWorktrees` 接线**：此前在非测试代码中没有任何调用点（注释声称 bootstrap 调用，实际没有）。现在启动的后台收尾里执行「先清 `icode/wt-*` 临时检出、再保留 `icode/ibot-*` 分支」——前者是崩溃会话留下的快照，后者是跨会话的工作成果，前缀不同是刻意的。2 个测试钉住（只删 wt-*、不在仓库里安静返回）。

### 六、启动不再为 bot 付一秒，沙箱故障不再匿名

- **启动回归修复**（本批 M4 自己引入的）：`EnableBotLogs` 原先在启动路径上同步跑三次 git（`rev-parse` / `worktree prune` / `worktree list`），本机实测 1605ms → **321ms**，其中 `ibots` 阶段 1293ms → 3ms。两处改动：`PreserveBotWorktrees` 先用一次临时目录扫描判断「有没有遗留 bot 检出」（`hasBotWorktrees`，约 1ms），没有就直接返回；有遗留时整段挪到后台 goroutine，不再占启动阶段。
- **`icode doctor` 新增沙箱体检**：`Status()` 只回答「后装没装上」，「能不能真起进程」是另一回事。本机就处在「后端在（appcontainer）、每个容器进程 exit 5 且零输出」的状态，用户只能从一条 `exit status 5` 去猜。新增 `sandbox.Probe`（跑一条 `cmd.exe /c exit 0` 之类的空命令）并在 doctor 输出结论：`❌ 后端在但起不了进程` + 排查方向，或 `✅ 生效（backend/network）`。
- **Auto 模式的「本会话不再问」以前是个摆设**：`sessionAllows` 只在 Agent 分支被查，Auto 模式点了「不再问」下一轮同一条命令照样弹窗。现在两种模式一致（硬边界 `isDenied`/`AllowedPaths` 仍先判），并把「持久化的单工具 deny」提到会话 allow-all 之前——用户对某个工具的明确拒绝比「别再问我」更具体。2 个测试钉住（Auto 记住/跨会话隔离/硬边界仍拒）。
- **bash 工具补一句可执行的下一步**：沙箱内 exit 5 且零输出时，在结果里附注「通常是本机安全策略/杀软阻止了容器进程，`icode doctor` 可确认」——模型不会对着裸的 5 反复重试。
- 测试：`probe_test.go` 5 个（健康/静默 exit 5/引述首行/无后端/Start 失败）、`TestHasBotWorktreesScansTemp`（探针只扫目录，同前缀的文件不算遗留）、`TestAutoModeSessionAllowAll` + `TestToolDenyOutranksSessionAllowAll`。

### 七、沙箱装了却跑不动时，auto 会明说降级

- **问题**：本机的 AppContainer 装上了，但每个容器进程都 `exit 5` 且零输出。旧逻辑「启动失败不回退」意味着每条命令都白跑一次再失败，模型只会对着裸的 5 反复重试。
- **`sandbox.CanRun(ctx, r, dir)`**：用 `Probe` 回答「这台机器能不能起进程」，结论按进程缓存（换后端时 `Init` 会重置）。`Status().Available` 只回答「后端在不在」，这是两个问题。
- **三处调用点统一规则**：bash 工具、后台任务、`/` 命令里的 `!shell`。auto 模式降级为无沙箱执行且结果里写明原因；on 模式仍然拒绝，不偷偷放开。探测目录优先用命令自身 cwd（在白名单内时），否则退回进程 cwd——避免把「目录不在白名单」误判成「机器起不了进程」。
- **测试前提不成立时 skip 而不是 fail**：`newTestRunner` 与 tool 包的 `installSandbox` 现在先探测，机器起不了进程就 skip 并写明原因。本机那 8 个长期红灯因此变成 skip（`icode doctor` 与工具结果里的降级提示负责暴露环境问题）。

### 八、`build.bat --all` 一条命令出三份二进制

- **`--all`**：`icode.exe`（console，CLI+桌面合一）+ `icode-desktop.exe`（desktop_only + windowsgui）+ `bin\icode-cli.exe`（副本）；构建后自检 PE 子系统（3=console / 2=windowsgui），把「CLI 勿加 `-H windowsgui`」的约定变成构建期自证。
- **全文转纯 ASCII**：cmd 按 OEM 代码页（936）逐行解码 `.bat`，UTF-8 中文注释会被切成命令，每次构建刷一屏 `'x' is not recognized`；`chcp 65001` 治不好。中文文档留在 ICODE.md / CHANGELOG.md。
- **注入 `main.GitCommit`**：此前 `build.bat` 产出的二进制 `version` 恒为 `commit: unknown`；现在有 git 就注入，不在仓库里退回 unknown。
- **4GB 机器的链接 OOM**：桌面目标用 `GOGC=20 -p 1`，先写 `icode-desktop.new.exe`，成功后才替换，失败不毁旧文件。

## v0.5.0 — 可靠性与发布信任：签名闭环、五维审查修复、评测门禁三件套 (2026-12-03)

> v0.4.3 之后 28 个提交的归并，主线三条：① 五维深度审查（引擎/智能层/工具链/多端/质量）的全部修复落地；② 评测与回归门禁成体系（fuzz / bench / evals nightly）；③ 会话漫游 MVP 上线。本版本同时完成 **minisign 发布签名闭环**——公钥正式内置，`icode upgrade` 从永久 fail-closed 转为可用。

### 一、引擎与智能层（五维审查修复）
- **回合并发模型**：同会话并发回合的时序修复；工具调用超时与预算收敛；thinking 内容全链路聚合展示（`b195df9`）。
- **缓存计量三件套**：缓存命中/节省/花费计量修正；thinking 全链路；Ollama `/v1` 端点兼容（`a6203e0`）。
- **流中断 fallback 续传**：流建立成功后中断自动切备用模型，不再丢输出报错（`6799fe5`）。
- **rolling merge**：二次压缩时摘要滚动合并不再清零历史轮次（`31ea638`）。
- **流式看门狗 panic**：修复空闲看门狗的 send on closed channel panic（`2a8d25f`）。

### 二、信任与安全边界
- hooks OnFailure 断链修复 + 双信任门 + CWD 投毒面收敛（`09ba0d5`）。
- MCP env 白名单 + SSE 消息上限 + 秘密目录遮蔽（`fd8a2cd`）。
- **Linux Landlock+seccomp 零依赖沙箱回退**，消除 bwrap 缺失时的 fail-open（`22c81de`）。
- **远程技能 provenance**：commit 固定 + sha256 审计链 + 重装警告（`1ea1ab9`）。

### 三、发布签名闭环（本版本起生效）
- minisign 密钥对 provision：公钥提交至 `scripts/signing/icode.pub` 并内置 `internal/update`；私钥仅存仓库 secret `MINISIGN_SECRET_KEY`，绝不入库。
- CI release job 未配置签名私钥时**故意失败**——宁可不发布，不发未签名二进制。
- `icode doctor` 报告签名配置状态；`ICODE_UPDATE_ALLOW_UNSIGNED=1` 逃生阀仅对未内置公钥的开发构建有效。

### 四、评测与回归门禁
- evals nightly + `evals/trend.json` 趋势历史：每晚真跑评测（`f892173`）。
- 4 个安全关键 fuzz target + nightly 门禁，种子即命中两个真实缺陷（`bd6675f`）；收录 `FuzzParseChecksums` 变异语料为回归种子（`40a568d`）。
- 6 个基准锚定热路径 + `bench_guard.sh` 基准回归门禁（`01909cd`）。
- 覆盖率 guard 扩充安全关键包 + 抬高过时 floor + mcp BOM 修复（`6163d14`）。
- gofmt 全仓库存量格式清零（`5aa7f4d`）。

### 五、会话漫游与多端
- **会话漫游 MVP**：全局事件总线 + `/api/events` SSE + attach 探测；桌面前端实时收流渲染——CLI 与桌面可接管同一会话（`ce6a076` + `a60dd8f`）。
- **port 多实例注册表**：按 cwd 发现，消除单实例端口覆盖竞态（`1c003db`）；VS Code 扩展接入后直达本项目后端。
- **子代理/团队预算注入**：BudgetGuard 贯穿 Task/fork/background/team 四条派发路径（`420f56b`）。
- **缓存前缀稳定性**：Anthropic `cache_control` 断点移到稳定基础 prompt（`93a5589`）。
- TUI 对标 Claude Code 视觉打磨：代码卡片背景+圆角、呼吸感分隔、工具行主参数（`861e331`）；Ctrl+C 空行二次确认退出语义（`27b154e`）。
- 桌面端收尾：网络诊断 doctor + 金额预算分析页 + VS Code 扩展测试 + 文档版本门禁（`c0bd917`）。

## v0.4.3 — MCP 补全：远程传输通了，双向通道也通了 (2026-10-25)

> MCP 有三条传输、两个方向、若干可选能力。这次把「只有第一条传输、只有一个方向」补成完整的客户端：SSE 之前是**完全不可用**的，Streamable HTTP 根本没有，服务端发来的请求一律被丢掉，列表只读第一页，工具结果里的图片和文件直接消失。

### 一、SSE（旧版 HTTP+SSE）传输此前 100% 不可用

`sseCall` 用 `c.stdin == nil` 判断「是否已连接」，而 `stdin` 只有 stdio 传输才会设置。于是任何一次工具调用都立刻返回 `mcp: server not connected`，即使握手完全成功。没有一条测试真的走过这条路径（OAuth 那组只验 401 重授权），所以一直没人发现。

握手顺序也是错的：旧实现把 `initialize` POST 到配置 URL 并期待在响应里看到 `endpoint` 事件；而规范里的顺序是先 GET 长连流、由流上的第一个事件给出 POST 端点，`initialize` 的响应回到这条流上。现在按规范实现，端点多等 15s 上限，拿到后立即开始读流、再发 `initialize`，`capabilities` / `serverInfo` / `instructions` 一起记录下来（以前完全丢弃，导致「能力集为 nil = 什么都支持」，会去问服务器根本不提供的 prompts/resources）。

### 二、新增 Streamable HTTP 传输（协议 2025-03-26 起）

单端点：POST 发 JSON-RPC，响应可以是普通 JSON，也可以是同一响应上的短 SSE 流；`Mcp-Session-Id` 贯穿后续请求，会话过期（404）自动重新握手一次并重放；关闭时 DELETE 释放会话；有独立的 GET 流（服务器不支持时 405，按可选处理）。OAuth 同样适用于它。

**自动识别**：`type: sse` 但地址其实是 `/mcp` 时，GET 会被回 405 或 POST 回 JSON —— 现在直接切到 Streamable HTTP 并继续，而不是报 `no endpoint event received from SSE server`。这是最常见的配置错误（把新式地址填进旧类型），不该让用户去查文档。

### 三、列表分页

`tools/list`、`resources/list`、`prompts/list` 现在跟随 `nextCursor`，最多 50 页，并检测游标不前进的服务器。之前只取第一页：工具超过 100 个的服务器，后面那些工具对模型等于不存在，而且**没有任何报错**。

### 四、服务端发起的请求（双向通道）

JSON-RPC 是双向的。以前所有带 id 的入站消息都被当作「自己请求的响应」，服务器发来的请求因此被静默丢弃——服务器 ping 之后等不到回应，就会判定客户端卡死。现在三种传输共用一个入口：

| 方法 | 处理 |
|---|---|
| `ping` | 回 `{}` |
| `roots/list` | 回工作区根目录（`app.Bootstrap` 会把当前目录设成 root） |
| `sampling/createMessage`、`elicitation/create` | 回 `-32601`：这两者需要宿主弹窗/借模型，需要用户明确同意，不能凭空编结果 |
| 其他 | 回 `-32601` 并带上方法名 |

应答在独立 goroutine 里发送，避免「用阻塞 POST 回复正在被阻塞的流」造成的死锁。

### 五、工具结果保真

`tools/call` 以前只拼接 `content[].text`，其余类型全部静默丢弃：截图回来是空字符串、文件资源凭空消失，模型只看到「工具成功了，这里什么都没有」。现在：

- `image` → 转成 `Attachment`（provider 能吃图），正文留 `[image image/png]` 占位；
- `audio` → 留 `[audio …]` 标记（provider 暂不吃音频，但不至于无声消失）；
- `resource` → 有 `text` 取正文，图片 blob 转附件，二进制 blob 报 URI/MIME/字节数；
- `structuredContent` → 只在没有正文时补上，避免和文本重复。

### 六、服务器 instructions 注入系统提示

`initialize` 的 `instructions` 是服务器说明「该怎么用我」的唯一渠道，此前既不记录也不使用。现在写入会话系统提示的 `# MCP SERVER NOTES` 段（独立锁，避免与 `e.mu` 死锁）；服务器断开后该段会被清空，保证缓存前缀能恢复原样。

### 七、配置与界面

- `type` 支持 `http`，并归一化 `streamable-http` / `streamableHttp` / `streamable_http` 等写法（WorkBuddy/Claude Desktop 的 mcp.json 就是这些拼法，导入时以前会原样存下，连接时报 `unsupported transport`）。
- CLI：`icode mcp add <name> --url <url> --type http`；`icode config mcp add` 允许只给 `--mcp-url`（远程传输不需要 `--command`）。
- `/mcp add <name> <stdio|sse|http> <command 或 URL>`：TUI 与 slashui 两处同步，远程类型第三个参数按 URL 处理。
- 桌面设置页：类型下拉加 `Streamable HTTP`，URL/Token 字段对远程类型统一显示。
- `PUT /api/mcp` 校验传输类型并给出可用取值，不再把非法值存进配置等到连接时才炸。

### 验证

新增 14 项测试，其中三条先证伪：SSE 调用（`mcp: server not connected`）、分页（4 个工具只发现 2 个）、服务端请求（`ping` 无人应答）。

- SSE：真实 httptest 服务器走完整握手 + 工具调用 + JSON-RPC 错误透传 + 能力记录；
- Streamable HTTP：会话头/协议版本头、分页、图片与资源内容、会话过期重握手、`Close` 发出 DELETE、SSE 配置自动识别；
- 分页与服务端请求：真实子进程假服务器的 `tools/list` 分两页，握手期发 `ping` 与 `roots/list` 并由工具回传是否收到应答。

`go build ./...`、`go vet ./...`、`go test ./...` 全绿；前端 `tsc` 零错误、23 文件 / 237 测试通过（串行）。

## v0.4.2 — CLI 的表格会折行了 (2026-10-25)

> 之前的表格是「量好列宽 → 超了就砍」。结果最该看的那一列（写着解释的那列）以省略号收尾，后半句直接没了；链接在单元格里连 URL 一起原样打印，还要占满列宽。

### 四处根因

| 问题 | 之前 | 现在 |
|---|---|---|
| 长单元格 | 夹到 30 列后 `truncVisible` 砍掉加省略号 | 按列宽折行，行高随最长单元格增长，边框仍然闭合 |
| 列宽分配 | 全部按比例缩小，一起掉到 4 格下限再被砍 | water-filling：放得下的列用自然宽度并退出分配，剩下的列平分剩余宽度 |
| 单元格里的链接 | `[查看](https://…)` 原样输出，URL 撑爆列宽 | 只显示 label（支持 OSC 8 的终端仍可点击）；无颜色终端保留完整 URL 供复制 |
| 省略首尾管道 | `a \| b` 这种标准写法塌成一行文字 | 判定改为「第二行是分隔行」，首尾管道可选，`\|` 按字面处理 |

表头加粗、`├─┼─┤` 分隔行、`└─┴─┘` 底边一起补齐；对齐标记 `:--` `--:` `:-:` 现在真的生效；单元格里的 `<br>` 变成换行而不是原样打印；空单元格补位对齐。

### 终端宽度

- 每一行严格不超宽，`100/80/70/60/45/34` 多宽度回归测试守着。
- 列平均宽度不足 8 格时不再硬画表格，退化为逐行文本 —— 每格只剩两个汉字碎片时，表格比纯文本更难读，而且退化不会丢列。

### 顺带修好的两个格式问题

- **中文段落被插空格**：模型硬换行的每一源行被 `join(" ")` 拼起来，于是中文句子中间多出一个空格（`这是第一行中文， 这一行接着…`）。现在只有接缝两侧都不是 CJK 时才插空格，英文仍保留。
- **列表续行顶格**：列表项换行后的第二行丢了缩进，看起来像新段落；三级嵌套渲染成同一层。现在按前导空格计算层级（2 列一级，最多 3 级），续行对齐到条目文字下方而不是项目符号下方。

### 一处渲染器内部修复

`wrapStyled` 的行尾复位判断用错了状态：它看的是「行首打开了什么样式」，于是**行内**才打开样式的行（比如折行的加粗单元格第一行）没有复位码，颜色会漏到边框和后面的内容上。现在按行末状态判断。同时新增 OSC 8 感知的宽度测量——旧代码找 `'\x1b'…'m'` 当序列，链接 URL 里带 `m`（`.com`）就会被提前截断。

### 验证

15 项新测试，其中两条（折行、中文空格）先撤掉修复确认变红，失败信息正好复现原症状：`cell text was truncated with an ellipsis` 与 `CJK lines were joined with a visible space`。

`go build ./...`、`go vet ./...`、`go test ./...` 全绿；前端无改动。

## v0.4.1 — 定时任务不再漏内存，关窗口不再卡十分钟 (2026-10-25)

> 两条都只在「长时间开着 + 跑定时任务」时才显形，所以一直没人报。第一条是内存单调上涨，第二条是关窗口时进程像死了一样。

### 1. 每个会话的上下文副本从未释放

引擎按 session id 缓存 `tokenopt.Optimizer`，那是整段对话的 messageLog（含 base64 附件）。代码里没有任何地方删除过它——`stopFns` 在轮次结束时会自清，`optimizers` 没有。

单次会话只开一个，影响有限。**定时任务把它变成永久泄漏**：每次触发都新建一个会话，跑完就再也不会被访问，但 optimizer 留在 map 里直到进程退出。一个 `every:5m` 的任务每小时新增 12 份完整上下文，挂一天近 300 份。

新增 `Engine.ForgetSession(id)`，一次清掉 `optimizers` / `doomLoops` / `stopHookBlocks` / `cuStreaks` / `stopFns`，并先取消正在跑的轮次（否则它会往已宣告结束的会话里继续写）。三个调用点：

| 调用点 | 场景 |
|---|---|
| `scheduler.runTask` 收尾 | 定时任务跑完（先取 `SessionStats` 再清，统计读的是同一个对象） |
| `server.forgetSession` | 会话被删除 / 回收站被清空 |
| `server.handleSessionClear` | 用户点「清空对话」 |

最后一条是**正确性问题，不是泄漏**：以前清空消息后 optimizer 里的旧历史还在，下一轮模型照样看得见，用户会以为清空失败了。这条路径故意不清权限授予——清空聊天记录不是重新征询授权的理由。

### 2. `Stop()` 会死等一轮最长 10 分钟的定时任务

`Scheduler.Stop()` 取消 tick 循环后做无条件的 `wg.Wait()`，但 tick 循环是**同步**执行 `runDue → runTask` 的，而 run 用的是 `context.Background()` + 10 分钟预算。于是关窗口时如果正好有任务在跑，进程要空等它跑完——最长十分钟，看起来就是「关了没反应」。

两处一起改：

- run 的 ctx 改为从调度器生命周期 ctx 派生，`Stop` 取消它，消费流时 `select` 监听 `ctx.Done()`——**这是取消能生效的关键**：即使 provider 永不关闭事件通道，消费者也能脱身；
- `Stop` 改用 `loopDone` channel + 5 秒上限（`WaitGroup` 给不了截止时间），超时就记日志放弃，让进程正常退出；`runDue` 每个任务前检查 ctx，停止请求落地后不再启动队列里剩下的任务。

`lifeCtx` 在 Stop 后刻意保留（已取消状态），这样与 Stop 竞态发起的 `RunNow` 拿到的是死 ctx，会立刻失败，而不是在半关闭的进程里再跑十分钟。

### 3. 顺带修掉的两处同源问题

- **会话列表被「定时任务」刷屏**：每次 run 都 `Create` 一个真会话且从不清理，跑一天多出几百条同名会话。新增 `Scheduler.SetSessionDiscard`，app 层接上硬删；只在流正常结束（或被输出上限截断、200ms 内等到关闭）时删，被 Stop 取消的 run 不删——那条路径上引擎正在写回部分输出，删了会和它抢。
- **`close` 语义**：`Stop()` 之前是幂等空转，现在依然可重复调用，也依然允许在 `Start()` 之前调用。

### 验证

新增 5 项测试，且逐个撤掉修复确认会变红：

| 测试 | 撤掉修复后的表现 |
|---|---|
| `TestForgetSessionReleasesPerSessionState` | `per-session state survived ForgetSession: optimizer` + 同一实例被复用 |
| `TestStopDoesNotWaitForAnUnresponsiveRun` | `Stop took 5.03s`（旧代码是 10 分钟） |
| `TestRunReleasesTheThrowawaySession` | `engine state ... was not released (forgot=[])` |
| `TestRunDiscardsTheThrowawaySession` | 会话行不会被删除 |
| `TestRunDueLaunchesNothingAfterCancellation` | `started 1 run(s) after cancellation, want 0` |

`go build ./...`、`go vet ./...`、`go test ./...` 全绿；前端无改动。

## v0.4.0 — 搜索从"能等半分钟"变成"几十毫秒" (2026-10-25)

> 侧栏是边输入边搜的（350ms 防抖），所以每敲一个字都发一次查询。在 5 万条消息、约 200MB 正文的库上实测：连续 5 个查询共 **30.2 秒**，其中 2 字查询一个就占 24.3 秒。修复后同样 5 个查询共 **63 毫秒**。

### 数字（5 万条消息，纯 Go SQLite，这台 4GB 机器）

| 查询 | 修复前 | 修复后 |
|---|---|---|
| `客户`（2 字，走 LIKE） | 24,297ms | 21ms |
| `客户经理`（走 FTS，1.6 万命中） | 1,644ms | 11ms |
| `构建成功`（走 FTS，3.3 万命中） | 4,184ms | 5ms |
| `保障方案调整`（0 命中） | 80ms | 3ms |
| `龘龘`（2 字，0 命中） | ~24s | 5 秒超时（见下） |

### 三处根因

- **LIKE 走的是全表扫描 + 临时排序**。查询计划是 `SCAN m` + `USE TEMP B-TREE FOR ORDER BY`：先把所有命中行挑出来，再整体排序取前 20 条。加了 `idx_messages_timestamp` 后计划变成 `SCAN m USING INDEX`，按时间倒序边走边停，凑够 20 条就结束——这是 24 秒变 20 毫秒的全部原因。
- **FTS 慢在排序，不在打分**。`ORDER BY bm25()` 必须先访问全部命中才能算分，3.3 万条命中就得全算一遍（实测 bm25 2.1 秒、时间戳排序 2.2 秒、按 rowid 5 毫秒）。两条排序路径一样慢，说明开销来自物化排序而非打分函数。改为 `ORDER BY messages_fts.rowid DESC`：索引本身按 rowid 输出，SQLite 直接停在第 20 行。
- **用户输入被当成模式**。`LIKE '%' || query || '%'` 没有转义，搜 `100%` 会匹配任何含 `100` 的行，搜 `a_b` 会匹配 `axb`。现在按字面转义并声明 `ESCAPE '\'`。

### 结果顺序变了（会影响观感，先说清楚）

搜索结果从 **bm25 相关度** 改为 **时间倒序**。原因就是上面第二条：相关度排序要求先把所有命中算完，常见词一次 4.2 秒。对一个短语精确匹配、结果动辄上万条的聊天日志搜索来说，时间序比相关度更有用，而且能配合 `LIMIT` 提前终止。这是本版唯一的行为变化。

### 搜索不再可能挂住整个应用

- 搜索单独走一条只读连接池（`Store.readDB`）。主池因为 `SetMaxOpenConns(1)`（`List()` 里那条游标的死锁防护）只有一个连接，以前一次慢搜索会把这条连接占住，连"保存刚发出的消息"都得排队。WAL 允许读写并行，所以独立连接互不影响。
- 每条搜索有 5 秒上限（`searchTimeoutDefault`），由 SQLite 的 `sqlite3_interrupt` 兑现。超时返回明确错误，而不是让搜索框静默卡半分钟。
- 内存库（`:memory:`）不建第二池——那会是另一个空库，所以测试模式仍走主连接。

### 剩下的真实限制

**1–2 个字的查询无法用 trigram 索引**，因为三角词元长 3 个字符，2 字前缀查不出任何词元（实测 `MATCH '客户*'` 返回空）。所以 2 字查询：

- 有命中 → 走索引边扫边停，几十毫秒；
- **零命中 → 必须全表扫描**，现在会在 5 秒后报超时（此前是冻结 20 多秒后返回空）。

`TestTrigramNeedsThreeChars` 把这条限制钉住了，免得以后有人把 3 字阈值调低"优化"出错误结果。

### 测试（7 项新增）

- 两条查询计划断言：LIKE 与 FTS 的计划里都不得出现 `TEMP B-TREE`，且 LIKE 必须用到 `idx_messages_timestamp`。这两条只在 schema/SQL 配合正确时通过，是"性能回归无人察觉"的解药。
- 通配符按字面处理：`100%` 只能命中 1 条、`a_b` 不能命中 `axb`。
- 超时确实生效：占住唯一搜索连接，50ms 内必须返回超时错误（而不是等 5 秒或永远等下去）。
- 搜索池独立：文件库有独立池，内存库没有。
- 写事务持有主连接时，搜索仍能在 3 秒内返回。
- 探查程序 `TestProbeShortQueryCost` 只在 `ICODE_SEARCH_PROBE=1` 时运行，数字写在上面的注释里，可复现。

`initSearchIndex` 单独建索引而不是放进迁移语句列表：它是唯一会在大表上建索引的迁移，被并发写入挡住时应当让搜索变慢并打日志，而不是让应用启动失败（与 `initFTS` 降级到 LIKE 的处理一致）。

## v0.3.9 — 数据库连接参数从来没生效过 (2026-10-25)

> 上一版体检里列的「唯一可能静默丢数据」的那条。症状不是变慢，是写不进去。

### `_busy_timeout=5000` 从来没被应用

- 连接串写的是 `?_journal_mode=WAL&_busy_timeout=5000`，那是 mattn/go-sqlite3 的写法。本项目用的是 modernc.org/sqlite，它只认 `_pragma=`（`applyQueryParams`），**其余键被静默忽略**——不报错，不警告。
- 实测结果：`PRAGMA busy_timeout` 返回 **0**，即「锁被占用时立刻失败」。CLI 和桌面端开着同一个 `icode.db` 时，后写入的一方会当场拿到 `database is locked (5) (SQLITE_BUSY)`。
- 修复后同一条并发测试里，第二个写入方等 **465ms** 拿到锁并成功。
- `journal_mode` 那条没坏，只是因为 WAL 是**写在库文件里**的持久属性，`migrate()` 里那句 `PRAGMA journal_mode = WAL` 一次就够。

### `foreign_keys` 只配了"当时那一条连接"

- `PRAGMA foreign_keys = ON` 写在 `migrate()` 的语句数组里，等于只配置了跑那个循环的那条连接。`database/sql` 在驱动报错后可以丢弃连接，新连接回来时 `foreign_keys = 0` —— `messages` 表上的 `ON DELETE CASCADE` 就此静默失效，删会话开始留下孤儿消息。
- 现在三条 pragma 都由 `sqliteDSN()` 以 `_pragma=` 形式下发，**每条新连接都会设置**。`migrate()` 里那两句已删除，避免出现两个改配置的地方。

### 顺带

- `sqliteDSN()` 拒绝路径里含 `?`：驱动在没有 `file:` 前缀时按第一个 `?` 切分，左半段原样交给 `sqlite3_open_v2` 且不做百分号解码。也就是说路径里有 `?` 时它会**打开另一个被截断的文件**而不是报错——宁可报错也不能写错库。
- 修正 `Store.Delete` 上一句过时注释（它说 `messages` 没有外键，实际声明了级联，只是老库的表结构不会因 `CREATE TABLE IF NOT EXISTS` 而更新，所以仍需手工删）。

### 测试（4 项新增）

- 两条独立连接池都要拿到 `busy_timeout=5000` / `foreign_keys=1` / `journal_mode=wal`，证明配置来自 DSN 而不是某次 Exec。
- `New()` 出来的 Store 自身同样三个值正确——DSN 写对了但没被 `New` 用上，同样算坏。
- 两个 Store 开同一个文件，第一个持写锁 400ms，第二个必须等待后成功（旧代码 0ms 就失败）。
- 路径含 `?` 必须报错。

## v0.3.8 — 四项"已经坏了"的功能修复 (2026-10-25)

> 这一版没有新功能。四条都是「代码在，但用不了」：语言服务器起来就被杀、长轮次被前端掐断、删掉的会话把权限留给了下一个同 ID 会话、每条 bash 命令前把整个 node_modules 复制一遍。

### 代码智能：语言服务器不再被启动上下文杀掉

- `Manager` 现在自己持有 `lifeCtx`，语言服务器进程绑在它上面，只有 `CloseAll()` 结束它（`internal/lsp/integration.go`）。此前把调用方的 context 一路传给 `exec.CommandContext`，启动路径的 10 秒超时一到就 `lcancel()`，gopls/pyright 起来即被杀。`LSP.Enabled` 默认开着，所以默认就踩。
- `StartLanguageServer` 的 ctx 降级为「就绪门」：已取消就直接不启动，握手本身仍由传输层的 30 秒超时兜底。
- **顺带修掉真正的成本**：传输层新增 `done` 通道，`readLoop` 退出（服务器崩溃、管道断开）或 `Close` 时关闭它，所有挂起请求立刻返回 `ErrTransportClosed`。原来每个请求都要白等 30 秒。实测该包测试从 40 秒降到 5 秒。

### 桌面：120 秒整轮硬超时改为空闲超时

- `chatStream.ts` 的 `STREAM_TIMEOUT_MS`（整轮上限）换成 `STREAM_IDLE_TIMEOUT_MS`（空闲上限）：每收到一个字节就重置，只有真的静默 120 秒才中断。后端 `handlers_chat.go` 早就写明「故意不设绝对超时——25 轮 go test / npm build 常年超 2 分钟」，前端这个上限等于把那些轮次全部掐死。
- 后端在工具执行期间每 15 秒发一个 `: ping` SSE 注释帧，前端按字节重置，所以「长时间安静但活着」的轮次不会被误杀；心跳帧本身不进 `onEvent`（它不是事件）。

### 权限：删除会话时清掉它的授权

- `permission.Gate.ClearSession` 此前**没有任何生产调用点**。删除会话只删数据库行，`allow-all` 与逐工具 allow 按 session id 留在内存里 —— 同 ID 的新会话（导入、恢复、客户端重试）会继承一个已经不存在的对话的授权。这是权限绕过，不只是泄漏。
- 新增 `Server.forgetSession(id)`，在硬删除与「清空回收站」两条路径上调用；回收站是批量删除，所以先取 id 列表再清。

### 快照：不再把依赖目录镜像进 undo 仓库

- `checkpoint.mirrorTree` 原来只跳过 `.git` 和 `.icode`。`SnapshotProject` 在**每条 bash 命令前**执行，于是第一次 bash 就把 `node_modules` 整个复制进 `.icode/undo`，磁盘翻倍；`copyFile` 用 `os.ReadFile` 无上限，仓库里有个大二进制就 OOM。
- 新增依赖/构建缓存跳过列表（`node_modules`、`vendor`、`target`、`.venv`、`__pycache__`、`.next`、`.turbo`、`.gradle`、`Pods`、`.terraform` 等，大小写不敏感），旧版本已经镜像进去的目录会在下一次快照时被清理；单文件上限 8 MiB；符号链接与其他非常规文件一律跳过；遍历过程检查 ctx，取消的轮次不会继续走完整棵树。

### 测试

- `internal/lsp/integration_test.go`：用测试二进制自身当桩语言服务器（真进程、真 JSON-RPC 帧），断言「调用方 ctx 过期后仍能连续应答 3 次」「CloseAll 后传输层不再应答」「服务器被杀后请求 2 秒内失败而不是 30 秒」。
- `desktop/src/lib/__tests__/chatStream.test.ts`：新增「持续有字节的 6 分钟轮次不得被中断」——旧代码该用例必失败。
- `internal/server/permission_cleanup_test.go`：删除会话后用 `Gate.Check` 断言写文件重新回到 `ask`；临时注释掉清理调用验证过这两项确实会失败（`decision after delete = "allow"`）。
- `internal/core/checkpoint/mirror_skip_test.go`：依赖目录不入镜像、旧副本被清理、超限文件跳过、正好等于上限的文件仍保留、项目根本身不被跳过、目录名匹配大小写不敏感。

## v0.3.7 — 浏览器进程兜底，设置页拆分 (2026-10-25)

> v0.3.6 让浏览器能交互，但它的清理还依赖 iCode 自己活着跑完 `close()`。这一版补上"iCode 被强杀怎么办"，并把 1,828 行的设置页拆开。

### 浏览器：进程树不再比主人活得久

- **Windows 用 Job Object 兜底**：`browser_job_windows.go` 在浏览器启动后立即把它放进一个 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` 作业对象。iCode 无论怎么退出——正常关闭、任务管理器结束、桌面端崩溃、终端被关——内核都会在最后一个句柄关闭时杀掉整棵树（renderer、GPU、crashpad）。这是唯一一条程序自己没跑完也会生效的清理路径。
- **Unix 用进程组兜底**：`browser_job_posix.go` 让浏览器以独立进程组启动（`Setpgid`），关闭时 `kill(-pgid)` 结束整组，而不是只结束父进程。
- **一次性渲染同样纳管**：`dump` / `screenshot` 的 `runHeadless` 原来是 `CombinedOutput` 一把梭（Start 与 Wait 都在里面，中间插不进作业对象），改为手动 Start/Wait，纳入同一套收尾。
- **收尾顺序修正**：先让进程树退干净，再删 profile 目录。顺序反了就是 v0.3.6 那个静默泄漏——`RemoveAll` 在句柄未释放时失败且不报错。
- **已知边界**（写在代码里，不做暗示）：句柄关闭到作业对象生效之间有一个理论窗口，Chrome 若在这个窗口里 fork 出子进程就会落在作业外；Windows 8 以前不支持嵌套作业、某些启动器已把我们放进作业时分配会失败，此时静默降级为"没有兜底"，不影响浏览。Unix 没有等价的内核保证，硬崩溃仍可能留下孤儿浏览器，由 1 小时孤儿目录清扫回收磁盘。

### 设置页拆分

- 1,828 行的 `pages/SettingsPage.tsx` 拆成壳 + 10 个模块：壳只剩导航/标题/页面切换（148 行），各页在 `components/settings/`（`PageGeneral` / `PageModels` / `PageMCP` / `PageSkills` / `PageBilling` / `PageShortcuts` / `PageDesktop` / `VoiceSettings`），共享版式在 `settingsStyles.ts`，小控件（`Section` / `Field` / `StatCard` / `Toggle`）在 `primitives.tsx`。最大单文件从 1,828 降到 391 行。
- 纯搬移，不改行为。拆分前后对比过 i18n key 集合与函数集合，零丢失。
- 关闭按钮补 `aria-label`（`settings.close`，三语文案同步），此前是一个只有图标的无名按钮。

### 测试

- `TestBrowserJobKillsChildWhenHandleCloses` / `TestBrowserJobKillsGrandchild`：用测试二进制自身当子进程，父进程只关句柄（等于崩溃），断言子进程与**孙进程**都被内核杀掉——renderer 是孙进程，只验证直接子进程说明不了问题。
- `TestBrowserTreeDiesWhenOwnerIsKilled`：真实浏览器，绕过 CDP `Browser.close` 与 `Kill`，只关作业句柄，断言浏览器在 15 秒内退出。
- 设置页新增导航回归测试：逐个点击 12 个导航项断言渲染不崩、标题跟随切换、关闭按钮生效。拆分后任何一个页面的 props 或 store 假设漂移，这里会先炸。

## v0.3.6 — 浏览器从"只读渲染"升级为"可交互" (2026-10-25)

> 此前 `browser` 工具只能一次性渲染页面取正文（`--dump-dom`），回答的是"这页写了什么"。现实里的网页任务大多是"登录、搜索、点进结果、读详情"——需要一个活着的浏览器。这一版把它做成会话。

### 能力

- **CDP 直连真实浏览器**：新增 `internal/core/tool/cdp.go`，一个约 200 行的 DevTools 协议客户端（请求/响应关联、超时、连接关闭时唤醒所有等待者）。没有引入生成式协议绑定——只需要十几个域，用不上几 MB 的结构体。
- **会话按对话复用**：浏览器实例以 `sessionID` 为键（`browserManager`），同一对话内的 `open → click → type → snapshot` 共享页面状态；不同对话互不干扰。空闲 10 分钟自动回收，`close` 立即释放。
- **动作集**：`open` / `snapshot` / `click` / `type` / `press` / `scroll` / `wait` / `eval` / `screenshot` / `close` / `dump`。
- **点击用真实鼠标事件**（`Input.dispatchMouseEvent` 按下+抬起），不是 `el.click()`。依赖 `isTrusted` 或指针坐标的框架（拖拽、日历、canvas 控件）只对前者有反应。
- **输入用 `Input.insertText`**，会产生 React 类受控组件能观测到的 `input` 事件；直接赋值 `.value` 不会。
- **页面快照**给模型一个可操作 + 可阅读的视图：把可见交互元素编号成 `[1] a "登录" -> /login`、`[2] input type=text placeholder="搜索"`，附带正文与滚动位置。ref 只在最近一次快照内有效，页面变化后需重新 `snapshot`。
- **快照分层返回**：导航与滚动返回完整快照（150 元素 / 3000 字），点击与输入只返回 25 元素 / 700 字的轻量快照——每次点击都塞一份完整页面会白烧上下文。

### 边界

- **私有地址默认拒绝**：与 `fetch` 同一套 netsec 策略，loopback 与内网段默认不可达（模型能驱动这个工具，而开发机 loopback 正是本地管理面板所在）。要驱动 `localhost:3000` 的开发服务器，在配置里打开：
  ```yaml
  browser:
    allow_private_hosts: true
  ```
  云元数据地址（169.254.169.254 等）无论开关都拦。
- **子资源不受策略约束**：导航前校验 URL，但页面自己加载的图片、脚本、iframe 不经过这道检查。这是能力边界，不做"已完全隔离"的暗示。
- **浏览器进程不进 OS 沙箱**：浏览器需要网络与大量系统权限，塞进 AppContainer 只能靠放行一切来维持可用。约束改为：私有临时配置目录（绝不打开用户真实 profile，cookie/密码/扩展都够不着）、URL 策略、空闲回收、关闭时整棵进程树结束。
- **页面跳转后复查**：`click`／`type(submit)`／`press` 之后会重新校验当前 URL，跳进不允许的地址立即报错并停止操作。配置了 `network.allowed_domains` 时对每次跳转都生效。

### 顺带修掉的两个真实缺陷

- **一次性渲染共用 profile**：原来固定使用 `%TEMP%/icode-browser`，两次调用会共享 cookie，并发调用还会抢同一把 profile 锁。现在每次 `MkdirTemp` 一个私有目录，用完删除。
- **关闭会话留下残留目录**：`Kill` 只结束父进程，Chrome 的 renderer/GPU/crashpad 子进程仍持有文件句柄，`RemoveAll` 静默失败——实测跑两次测试留下两个目录。改为先发 CDP `Browser.close` 让整棵进程树自己退，再兜底 `Kill`、等进程退出、带重试删除；并新增启动时清理超过 1 小时的孤儿目录。

### 测试

- `cdp_test.go`：假 CDP 服务端验证响应关联、协议错误传递、超时按 context 返回、`Close` 唤醒挂起请求、迟到响应不串到下个调用。
- `browser_test.go`：默认拒绝 loopback、开关放开后仍拦元数据、非法 scheme 拒绝、快照渲染、ref 解析。
- **真实浏览器端到端**（无浏览器时跳过）：启动 → 导航到本地页面 → 快照抓到链接/输入框/按钮 → 用 ref 点击（断言页面标题被改为"已点击"，证明真实事件到达了 handler）→ 输入中文（断言 `value` 正确）→ 关闭后 profile 目录已被删除。

## v0.3.5 — 正确性批次：隔离、错误回灌与信任边界 (2026-10-25)

> 这一版不新增功能。修的是"功能看起来有了、实际语义不成立"的四类问题——它们都不会报错，只会让用户以为自己在安全地使用。

### A · 子代理隔离变成真的

- **执行根走上下文**：新增 `tool.WithProjectDir` / `ProjectDirFromContext` / `NormalizeArgs`。子代理的相对路径与 bash `cwd` 在工具入口统一解析到本次运行的根目录，不再靠提示词"告诉"模型去 worktree。此前 `isolation: worktree` 只是把路径写进 prompt，文件工具和未指定 `cwd` 的 bash 仍在进程原目录执行。
- **不再共享可变状态**：`sessionID` 由上下文携带，`Runner.sessionID` 降级为 out-of-band 兜底。两个并发 Task 调用不会再互相覆盖会话身份。
- **worktree 创建失败即终止**：原来会打一行警告后回退到用户仓库，这类"静默降级"正是隔离最不该有的行为。
- **worktree patch 终于能返回了**：原实现把 patch 追加在 `defer` 里，而 Go 在 defer 之前就求值了返回值——**没有任何一次调用真的收到过 patch**。现在改为运行结束后显式收尾，并区分「patch 可应用 / 已提交到分支 / 导出失败但分支保留」三种结果。

### B · 工具失败不再变成空白

- 新增 `tool.ResultText`，主引擎与子代理共用：失败时同时保留输出和错误。此前主引擎只在 `Content == ""` 时补错误，导致"有输出但失败了"的结果丢掉原因；子代理更彻底，只写 `Content`，`Error` 从未进入 `tool_result`。
- **`snip` 不再删除失败的轮次**：`RemoveRejectedRounds` 原来按"本轮所有调用都失败"判定并整轮删除，把模型唯一能用来纠正的编译错误、超时信息一并删掉——表现就是模型反复重试同一个坏调用、看起来像在无视报错。现在只有 `ToolResult.Denied`（用户或策略拒绝）才触发删除。

### C · 模型可达的进程入口

- **Git 工具锚定执行根**：`git_diff/commit/status/log/branch` 现在在本次运行的根目录执行，子代理的 git 操作不再打到用户仓库。
- **禁用仓库内可执行配置**：统一加上 `core.fsmonitor=false`、`core.pager=cat`、`diff.external=`、`protocol.ext.allow=never`，并把 `core.hooksPath` 指向一个不存在且不创建的路径。此前模型只要往 `.git/config` 写一条 `core.fsmonitor`，一次 `git status` 就能执行任意程序，完全绕过 bash 沙箱。
- **`git_commit` 默认跳过 hooks**（`--no-verify`），结果里明说跳过了；需要时传 `run_hooks: true`。hook 是工作树里的脚本，模型自己能写。
- **项目级斜杠命令的 `!shell` 默认不执行**：`.icode/commands/*.md` 属于仓库数据，需要在 frontmatter 显式写 `allow-shell: true`；`~/.icode/commands` 下的用户命令不受影响。斜杠命令的 shell 在执行时也会尝试进入当前沙箱。

### D · 计数与统计

- **Agent Team 的 token 归零修复**：leader 拆解、成员并行、评审、leader 汇总四个阶段的用量都计入 `TeamResult.TotalTokens`，此前逐处丢弃、结果通常是 0。
- **子代理 doom loop 判定改为调用签名**：按"工具名 + 规范化参数"连续计数，任一不同调用即重置。原来按工具名累计且永不重置，读四个不同文件就会被判死循环。

### E · 三项可验证性能力

- **任务级评测 `icode eval`**：`internal/eval` + `evals/`。每例复制 fixture 到独立 workspace，子进程使用私有 `HOME`/`USERPROFILE`、清空 `ICODE_MANAGED_CONFIG`、只 seed 被测 provider 的凭据；判定**只用退出码与文件哈希**，不用 LLM 打分；`unchanged` 锁定测试文件，防止"改测试让它过"。报告含 suite/二进制 SHA256、provider/model、逐例耗时、token 与工具调用数。
- **本地审计 `icode audit`**：`internal/audit` 写 JSONL，只记元数据（工具、路径、决策、耗时、是否沙箱），不记参数与输出。包级默认关闭，由 `app.Bootstrap` 按配置开启——否则单测也会往用户 home 写文件。
- **域名级网络策略**：`network.allowed_domains` / `denied_domains` 接在 `fetch` 的 URL 校验上（SSRF 检查之后、重定向同样经过），只作用于模型发起的外部抓取，不影响模型调用、OAuth 与 MCP 传输。

### 测试

- 新增 `runner_isolation_test.go`：真实 git 仓库 + 脚本化 provider，验证 worktree 内的写入不落到工作树外、patch 出现在返回值里、隔离失败不执行任何工具、四个不同写入不被误判、失败的工具结果带错误文本回到下一个请求。
- 新增 `doomguard_test.go`、`result_text_test.go`、`tools_git_test.go`、`slashcmd/trust_test.go`，并为 `snip` 补"失败但已执行"的轮次不被裁剪。
- `go build ./...`、`go vet ./...`、`gofmt -l`、`go test ./...` 全绿。


## v0.3.4 — 沙箱（批次 5：Linux / macOS 后端 + 首次授权当场可见）(2026-10-17)

> 前三批只覆盖了 Windows。在 Linux 和 macOS 上，`mode: auto` 什么都保护不了——它老老实实说"没有后端"，但那意味着这两个平台的用户拿到的是一个只存在于文档里的安全承诺。这一版把后端补齐，并且把「首次授权」这件最容易被含糊掉的事摆到命令输出里。

### A · Linux：bubblewrap

- 新增 `internal/sandbox/platform_linux.go`。选 bwrap 而不是 Landlock，原因是 Landlock 只能收不能给：它没法在拒绝写入的进程上再开一个可写目录，而沙箱必须让工作区可写。bwrap 用一次挂载命名空间同时表达两半——`/` 只读、工作区 bind 成可写。
- 边界内容：`--ro-bind / /` + `--dev /dev` + `--proc /proc` + `--tmpfs /tmp`，工作区与工具链缓存在挂载后 bind 成可写，`--unshare-pid/ipc/uts` 隔开可见范围，默认 `--unshare-net`。`TMPDIR` 重指向私有 tmpfs，否则写入会落到沙箱内不可写的真实 `/tmp`。
- **不改任何文件权限**。Windows 必须往目录 ACL 里写 ACE，Linux 靠在进程自己的命名空间里表达同一条授权，所以这里没有授权记录可列、也没有东西需要撤销——这件事直接写在启动 notice 里，免得看过 Windows 版本的人以为也改了磁盘。

### B · macOS：sandbox-exec

- 新增 `internal/sandbox/platform_darwin.go`。SBPL 以 `(deny default)` 起步，放行进程、信号、sysctl、mach-lookup、共享内存这些"任何二进制启动都要用"的原语，再单独开写权限。
- 能做的：写限制在工作区 + 工具链缓存 + 用户的 0700 `$TMPDIR`；默认断网；`~/.ssh`、`~/.aws`、`~/.gnupg`、`~/.config/gh`、`~/.icode`、`Library/Keychains` 逐个 deny 读。
- **做不到的**：读不能整体限制。全盘放行再挖掉几个洞是唯一能让日常工具跑起来的形式，所以 notice 里明说"读视为不受限，只有凭据目录被单独拒绝"，而不是让表格看起来比实际更严。
- SBPL 的规则是**最后匹配者生效**，所以凭据 deny 必须写在 `(allow file-read*)` 之后。写反了不会报错，只会静默失效——测试断言的正是这条顺序，不只是"存在"。

### C · 自检决定可用性

- 两个后端都在构造时跑一次**真实调用**：用与运行时完全相同的构造逻辑跑 `/bin/sh -c "exit 0"`。探针通过才返回 runner；runner 非 nil 就等于可用，`Available()` 不再需要猜。
- 这抓的是两类只有真跑才暴露的问题：`bwrap` 不存在或**非特权 user namespace 被禁用**（Ubuntu 23.10 起的 AppArmor 限制），以及 SBPL 语法错误。用简化版探针会漏掉第二类——探针通过而真跑失败，比没有探针更糟。
- 自检失败的处理沿用既有语义：`auto` 降级并说明原因，`on` 直接拒绝执行 shell 命令。**没有一条路径会静默回退**。

### D · 首次授权，在命令输出里说

- 之前三批留下的最后一处含糊：默认 `mode: auto`，第一次在某目录跑命令时后端就写了 ACE，而用户既没被问、也没被告知，只能事后翻设置页才知道。
- 现在 `sandbox.RecordGrant` 把新授权记进一个待公告队列，`TakeNewGrants` 取出即清。bash 工具、后台任务、`!` 命令三条路径在执行点取一次，把一行「沙箱已为 X 添加访问权限，可在设置中撤销」写进**这条命令自己的输出**——并通过实时进度通道发一遍，因为 UI 渲染 bash 靠的是那条流而不是最终结果。
- 只在**真正新增**时公告；复用已有授权不重复。没写进记录文件的授权也不公告——那种情况本来就走 notice 报错了，再公告一次等于让用户去找一条查不到、也撤不掉的行。
- 启动失败不公告：`Start` 就失败时没有授权发生，多说一句只会让人以为磁盘被改了。

### E · 凭证卫生

- `.gitignore` 补上 `*.token`、`.netrc`、`.pypirc`、`credentials.json`、`gha-creds-*.json`、`*.pem`、`*.p12`（已确认不会误伤已跟踪文件）。
- 工作树中已无明文 PAT，仅测试夹具里的假样例（`ghp_abcdefghijklmnopqrstuvwxyz`）。但泄露仍留在两个历史提交（`93995c8`、`b772d7c`）里，**只能靠轮换使旧值失效**——清理历史会改写全部 commit hash，对已发布的仓库代价更大。轮换步骤见下方"待办"。

### 验证说明

- **Windows / Linux 后端已端到端验证**；**macOS 后端仅交叉编译 + 单元测试**（`GOOS=darwin` 编译与 vet 通过），尚未在 Mac 上实机跑过。README 已按此标注，不把未验证的东西写成已验证。
- 新增测试：Linux 6 项（只读根、工作区内可写、网络开关、TMPDIR 落在私有 tmpfs、不存在的可写路径被丢弃、命令分隔符位置）、macOS 7 项（deny default、写白名单、凭据 deny 的顺序、网络两态、路径转义、只列真实存在的凭据目录）、授权公告 2 项（只报一次、写失败不报）。
- `go build ./...`、`go vet ./...`、`gofmt`、`go test ./...` 全绿（Windows 侧）；`GOOS=linux` 与 `GOOS=darwin` 下 `go build ./internal/sandbox` 与 `go vet ./internal/sandbox` 均通过（全量交叉编译在 Linux 上仅卡在第三方 `systray` 的 cgo 依赖，与本次改动无关）。

## v0.3.3 — 沙箱（批次 4：`!` 命令范围 + 说清边界）(2026-10-17)

> 三个能到达 shell 的入口——bash 工具、后台任务、用户 `!` 命令——前两个已经封上，第三个一直开着，而且是**静默地开着**。最糟的不是它没受限，是「沙箱已启用」这句话让人以为它也受限了。这一版不是简单地把它关进去，而是让范围变成明确的、由用户决定的事。

### A · `!` 命令默认不受限，且明说

- 新增 `sandbox.confine_user_shell`，**默认 false**。理由不是偷懒：`!` 后面的命令是拥有这台机器的人亲手敲的，不是模型生成的。把它关进沙箱会直接破坏日常操作——`git push` 没网、`!code .` 起不了编辑器、`!cd ..` 之后什么都读不到。升级不该让 `!` 变成摆设。
- 真正的问题是不透明，所以：沙箱已启用而 `!` 不受限时，第一次执行 `!` 会打印一行说明，讲清"你自己的命令与模型发起的命令不同"、以及怎么改。**只提示一次**——每次刷屏会训练用户忽略它。
- 设为 true 后，`!` 与模型命令**完全同一条边界**：同样的 AppContainer、同样的网络策略、同样的可写范围。不放宽也不加严。

### B · 三个入口共用一套判定

- 新增 `internal/tui/shell_exec.go`：`shellArgv` 统一构造 argv（此前 raw 模式与 line 模式各写一遍平台判断，其中一处还在用 `os.Getenv("OS")` 猜 Windows）。`runUserShell` 统一决定走不走边界。
- 后端启动失败**不回退**，错误里明说"沙箱拒绝执行该命令"。三条入口同一条规则：会自己让路的边界不算边界。
- 空工作目录**拒绝执行**而不是继承父进程 cwd——继承来的目录对容器令牌没有权限，会失败在一个毫无指向性的错误上。
- 非零退出码转成 `exit status N`，与 `os/exec` 文本一致，转录看起来与未隔离时没有差别。

### C · 状态与设置

- `sandbox.StatusInfo` 新增 `confine_user_shell`，但**只在真的装了后端时才为 true**。记录了一个意图却没有边界，报成"已受限"正是沙箱本该消除的那种虚假保证。
- `sandbox.ConfineUserShell()` 走包级状态，由 `Init` 在 defer 里记录——所有提前返回路径（off / 不支持 / 失败）都会写上，不会有"设了但没记住"的分支。
- 设置页新增开关「用户命令（!）同样受限」，并在沙箱启用但该项关闭时显示一行警告，把缺口直接说出来。

### D · 验证

- Go 新增 8 项。TUI 层 6 项用假后端验证**路由决策**（默认不走后端 / 开启后走且传对 dir 与 argv / 非零退出文案 / 空目录拒绝 / 启动失败不回退），不依赖真实 ACL，因而不污染源码树；沙箱层 2 项覆盖 `Init` 记录与 `Status` 不越报；接口层 2 项覆盖持久化与默认值为 false。
- 前端新增 3 项：默认未勾选且显示缺口警告、勾选后发出 `{confine_user_shell:true}` 且**重启前警告仍在**（提示跟 runtime 走，不跟配置走）、无后端时不显示缺口警告。
- 全量 `go build` / `go vet` / `gofmt` / `go test ./...` 全绿；`tsc --noEmit` 零错误。



## v0.3.2 — 沙箱授权可见、可撤销（批次 3）(2026-10-17)

> 前两批把边界装上了，但留下一个说不过去的状态：为了在隔离里跑命令，后台会往项目目录的访问控制列表里写一条 ACE——这是**对用户磁盘的持久改动**，而用户既看不见，也撤不掉。一个只能通过 `icacls` 才能发现的改动，不能算"用户同意的改动"。这一版把它翻到台面上。

### A · 授权记录落盘

- 新增 `internal/sandbox/grants.go`，把「哪些目录被写过 ACE」记到 `~/.icode/sandbox_grants.json`。此前这份信息只活在 `acRunner.granted` 这个进程内 map 里，进程一退就归零。
- 写入用 tmp + rename，避免崩溃时留下截断文件——这份记录是"改过什么"的唯一证据，半个 JSON 等于没有。
- 记录损坏时**不阻断执行**，按空列表处理。丢了记录很糟，但因为簿记坏了就拒绝跑命令更糟；下一次授权会重新写入该条目。
- 路径比较跟随平台语义：Windows 大小写不敏感。否则用户按资源管理器里的写法撤销，会静默匹配不上。
- 记录写入失败不失败命令，改为在 `Status().notices` 里说明「已授权但无法记录」——ACE 已经在 DACL 里了，此时报错只会让用户以为命令没执行。

### B · 撤销链路

- `sandbox.Revoke(dir)` 先删 DACL 条目、再删记录。顺序反了会在 DACL 更新失败时留下一条"未记录的真实授权"，那正是本版要消灭的东西。
- 返回 `granted bool`，区分「确实删掉了」与「本来就没这条」，UI 不会替没发生的事邀功。
- 同步清空 runner 的内存缓存。这是最容易漏的一步：缓存里还写着"已授权"，下一条命令就会跳过 DACL 复查、以容器令牌直接启动，然后失败在一个毫无指向性的 access denied 上。
- 目录已被删除时直接从记录清理并返回 `revoked=false`。否则用户删了项目，设置页就留下一条永远清不掉、点了就报错的行。

### C · 接口与设置页

- 新增 `GET /api/sandbox/grants`（返回列表 + `revocable`）与 `DELETE /api/sandbox/grants`（body 带 path）。`revocable` 由平台决定，避免在未实现撤销的平台上摆一个只能失败的按钮。
- 设置页新增「已授权的目录」：逐条显示完整路径、撤销需二次确认、撤销失败保留该行并报错（不假装成功）。
- 从 `off` 切回 `auto`/`on` 时弹确认框，明确写出"会向工作区目录写入一条访问控制条目、可在下方撤销"，取消则不发请求。这是唯一会开始产生新 ACE 的转折点，值得先问一次。
- 三语言文案齐备。

### D · 验证

- 新增 13 项 Go 测试。记录层 8 项：往返、幂等（`ensureAccess` 每条命令都跑，记录不能跟着增长）、只删目标条、平台路径比较、损坏文件、缺失文件、空路径拒绝、已删除目录清理。接口层 3 项。真机 ACL 端到端 2 项：撤销后 DACL 里确实没有容器 SID、**下一条命令能重新授权**（这一条专门守着缓存失效）、从未授权的目录返回 false。
- 前端新增 11 项：列表渲染、空态、二次确认不误发请求、撤销后移除行、`revoked=false` 时不谎称撤销、失败保留行、不可撤销平台禁用按钮、确认框出现/取消/确认三条路径、非关闭态切换不打扰。
- `go build` / `go vet` / `gofmt` / `go test ./...` 全绿；`tsc --noEmit` 零错误；前端 **231 项 / 23 文件**全绿。


## v0.3.1 — 操作系统级沙箱（批次 2：后台任务接入 + 设置页状态）(2026-10-17)

> 批次 1 只封住了前台 bash。`run_in_background=true` 的后台任务仍走 `exec.Command`，跑的是完整用户权限，而且它比前台更容易出问题——它脱离了 agent 循环，进程能一直活着。这一版把这条口子关上，并且让用户能在设置页看见边界到底装没装上。

### A · `bgtask` 接入沙箱

- `bgTask` 现在二选一持有进程：`*exec.Cmd`（无沙箱）或 `sandbox.Handle`（有沙箱）。两者不是同一类型——Go 的 `SysProcAttr` 无法表达 `SECURITY_CAPABILITIES`，所以没有能覆盖两者的单一类型。
- 沙箱内后台任务的输出经 `Spec.OnOutput` 写进**同一个 1 MiB 环形缓冲**，`task_output` 看到的分帧与前台一致。
- `launch` 失败**直接返回错误，不回退到无沙箱执行**，错误文案明确说"为避免绕过隔离已取消执行"。后台任务是最容易逃出 agent 视野的地方，恰恰不能在这里"看情况让路"。
- `wait` 把后端的非零退出码还原成 `exit status N`，与 `os/exec` 的错误文本一致，UI 与既有调用方无需区分两条路径。
- `killProcess` 统一终止语义：有句柄走 `Kill()`，否则 `Process.Kill()`。`cancelTask` 显式杀进程**而不是依赖后端监听 ctx**——"停止就是停止"不该取决于某个后端有没有接好 context。
- 抽出 `resolveConfinedDir`，前台与后台共用。空目录以前靠继承父进程 cwd 侥幸可用；沙箱里继承的目录对容器令牌没有权限，`CreateProcess` 会报"目录名无效"，所以必须显式解析。

### B · 沙箱状态进入设置页

- 新增 `GET/PUT /api/sandbox`。GET 同时返回 **runtime（此刻真正生效的）** 与 **config（下次启动生效的）**，因为两者会不一致：`auto` 在无后端的平台上存的是 auto 却按无隔离运行；改了模式但没重启也是不一致。
- PUT 校验 mode 取值、归一化 network（非法值落为 deny，而不是原样回显）、并返回 `restart_required`。沙箱在启动时构建（profile、DACL 授权、私有临时目录都无法热替换），所以不假装改动即时生效。
- 设置页「安全沙箱」区块从纯说明文字换成真实状态：徽标按 runtime 判定（配置了但没装上显示警告色，绝不显示绿色）、后端名、模式切换、重启提示、以及 `Init` 的降级原因列表。
- `sandbox.Status()` 在 `Init` 内以 defer 记录，任何提前返回路径都会写状态——避免报出一个并未安装的边界。

### C · 验证

- 新增 9 项 Go 测试：后台任务确实走沙箱（断言句柄存在且无 `exec.Cmd`）、读工作区外文件被拒、写工作区正常、`kill=true` 真能终止沙箱内进程；接口层 4 项覆盖运行时/配置分离、非法 mode 拒绝、保存后要求重启、network 归一化。
- 新增 5 项前端测试：启用态与后端名、未启用态不谎称、notices 展示、保存后提示重启、保存失败不静默。
- 前端 **220 项 / 23 文件**全绿；`go vet` / `gofmt` / `go test ./...` 全绿。

## v0.3.0 — 操作系统级沙箱（批次 1：Windows AppContainer + bash 工具接入）(2026-10-17)

> 审查报告 P0-1 的落地。此前 bash 的全部防护都在**进程创建之前**：权限门只看命令字符串，23 条正则追不上构造型命令，`exec.Command` 跑的是完整用户权限。这一版把边界挪到内核，命令能不能通过规则变得无关紧要——越界操作由操作系统直接拒绝。

### A · 新增 `internal/sandbox`

- 平台无关核心：`Mode`（auto/on/off）、`NetworkPolicy`（deny/allow）、`Spec`/`Result`/`Handle`/`Runner` 接口、`Init` 统一探测与降级、包级 `Active()`。
- **降级语义**：`auto` 不支持就告警后继续；`on` 不支持则**拒绝执行**；`off` 显式关闭并提示。`Init` 返回 notices 由调用方展示，不做静默降级。
- `ParseMode` 对未知值回退 `auto`——配置写错不能悄悄把沙箱关掉。

### B · Windows AppContainer 后端（`appcontainer_windows.go`）

- 自建 `CreateProcessW` + `STARTUPINFOEX`（Go 的 `os/exec` 不支持 `SECURITY_CAPABILITIES`），一次 profile 创建、全程复用。
- 工作区按需授权：读取现有 DACL → `SetEntriesInAcl` 合并 → `SetNamedSecurityInfo` 写回，**保留原有全部 ACE**（测试用 SID 集合比对守住这条）。
- 子进程环境：注入独立临时目录（`%TEMP%\icode-sandbox`）+ `TMP`/`TEMP` 重定向，**不授权整个 `%TEMP%`**——否则沙箱能读其他进程的临时文件。
- 取消语义在 backend 内实现：`ctx.Done` 直接 `TerminateProcess`，调用方只管 `Wait`。

### C · 三个只有实测才会发现的问题

1. **`SECURITY_CAPABILITIES.Reserved` 是 `DWORD`**。写成 `uint64` 让结构体从 24 字节变 32，`UpdateProcThreadAttribute` 返回 `ERROR_INVALID_PARAMETER`（"参数错误"），完全指不出原因。
2. **传 UTF-16 环境块必须同时置 `CREATE_UNICODE_ENVIRONMENT`**。否则系统按 ANSI 解析，每个条目都解码成空名，`CreateProcess` 报 `ERROR_ENVVAR_NOT_FOUND`（203）。
3. **AppContainer 打不开 `NUL` 设备**。`\Device\Null` 的 DACL 只有 `Everyone / SYSTEM / Administrators / Restricted Code`，没有 AppContainer 组；而 Go 工具链计算 build ID 时会 `open NUL`，导致 `go build` 直接失败。已通过给该设备补一条容器 SID 的 ACE 解决（设备不存数据，不扩大实际暴露面）；DACL 不可写时降级为"沙箱内不能构建"，并在 notices 里说明。

另外两个 Go 陷阱：`envBlock` 的 `*uint16` 转 `uintptr` 后必须 `runtime.KeepAlive`，否则 GC 可能在 `CreateProcess` 期间回收环境块（表现为子进程卡死）；`ConvertSidToStringSidW` 在 advapi32 而非 kernel32。

### D · bash 工具接入

- `BashTool.Execute` 在 `sandbox.Active() != nil` 时走 `runConfined`：同样的超时上限、输出截断、流式进度，只有边界不同。
- **启动失败不回退到无沙箱执行**——静默降级会让沙箱看起来存在、实际可选，比没有更糟。

### E · 配置

```yaml
sandbox:
  mode: auto            # auto | on | off
  writable_paths: []    # 额外可写目录（工作区与 Go 缓存自动处理）
  network: deny         # deny | allow
  grant_workspace: true # 允许为工作区写入 ACE
```

### F · 实测结果（本机 Windows 10 Pro / x64）

| 用例 | 结果 |
|---|---|
| `type %USERPROFILE%\icode-sandbox-probe.txt` | 拒绝 ✅ |
| `dir %USERPROFILE%` | 拒绝 ✅ |
| `echo x > C:\Windows\Temp\...` | 拒绝 ✅ |
| 工作区写文件 / 读授权前已存在的子文件 | 正常 ✅ |
| `echo hi > NUL`、`type NUL` | 正常 ✅（补 ACE 后） |
| `go build` 一个最小 module | 成功产出二进制 ✅ |
| `Kill()` 终止 `ping` 长任务 | 立即退出 ✅ |

测试：新增 **19 项**（沙箱包 16 + bash 工具端到端 3）。

### G · 未完成（明确列出）

- **后台任务（`bgtask`）与用户 `!` 命令尚未接入**。前者在批次 2，后者按设计不沙箱（用户自己敲的命令，威胁模型不同）。
- **Linux / macOS 后端未实现**，`newPlatformRunner` 在非 Windows 返回不支持——本机无法验证，不写未验证的代码充数。
- 设置页尚无沙箱开关与后端状态显示，当前只能改 YAML。
- 首次启用会向项目目录写入一条 AppContainer ACE（可撤销，`sandbox.RevokeWorkspace` 已提供，尚未接到 UI）。

## v0.2.2 — ChatPage 拆分第二批：Composer 独立 + 键盘行为测试 (2026-10-17)

> 承接 v0.2.1 的拆分。上批只搬了「没有 JSX」的传输层，这批把输入区整体搬成受控组件，并补上此前一条都没有的键盘行为回归测试。

### A · `Composer` 独立成组件

- 输入区（附件预览 / ctx 进度条 / 文本框 / 语音 / 发送停止 / 模式行 / token 行 / 计划确认条）从 `ChatPage.tsx` 移入 `components/Composer.tsx`。
- **边界选择**：输入历史、slash 菜单高亮索引、浏览前草稿留在组件内部——它们只描述"打字手感"，页面从不需要读；附件、流式标志、语音、计划确认保持受控——发送路径要读附件，语音还持有 `AudioContext` 与后端调用。
- `filterSlash` / `slashSel` / `handleKeyDown` 从页面移除，键盘规则（Enter、Shift+Enter、Tab 补全、↑↓ 历史、Tab 切模式、@ 唤起选择器）集中在组件内。
- 页面侧净减 325 行（2,345 → 2,020），`Composer` 477 行。

### B · 修掉拆分过程中暴露的一个真实回退

- 原页面注释写着「Allow image-only sends: a pasted screenshot with no caption is valid」，但发送按钮的 `disabled` 只看文本，**只有附件的状态下按钮是灰的**，只能靠 Enter 发送。
- 初版 `Composer` 把 `submit` 写成空白即返回，导致"粘贴截图 + 直接回车"彻底失效——由测试 `sends an image with no caption` 捕获。
- 现以 `canSend = 文本非空 || 有附件` 统一门控 Enter 与按钮，图片无文字也能发。

### C · 测试

| 范围 | 条数 | 覆盖 |
|---|---|---|
| 发送 | 6 | 空白拦截、Enter 提交并清空、Shift+Enter 换行、按钮态、↑ 历史召回 |
| 流式与语音 | 3 | 发送↔停止切换、`aria-pressed` 跟随、转写中禁用麦克风 |
| 附件 | 4 | 图片内联预览、PDF 名称卡片、精确删除、无文字图片可发 |
| slash 与模式 | 3 | `/clear` 补全、Tab 循环模式、`@` 唤起选择器 |
| 计划确认 | 2 | 条件渲染、接受/放弃回调 |

前端测试总数 197 → **215**；`ChatPage.tsx` 与 `Composer.tsx` 合计 2,503 行（拆分前单文件 2,477，净增的是 props 声明与注释，用于换取可测试性）。

## v0.2.1 — ChatPage 拆分第一批：传输层与后端发现独立成模块 (2026-10-17)

> v0.2.0 的「未完成」表里写着「先抽 `useChatStream`/`MessageList`/`Composer`，配 10 条关键测试」。本版完成其中**风险最低、覆盖收益最大**的一块：把流式传输与后端发现从 2,477 行的页面里搬出来，并补上此前完全缺失的测试。

### A · SSE 传输独立为 `lib/chatStream.ts`

- `streamChat` / `sessionStreams` / `encodeWav` / `estimateCost` 原本是 `ChatPage.tsx` 末尾的模块级函数，**无法在不挂载整页的情况下测试**。
- 拆帧规则（一帧被 TCP 切成两半、一帧多条、注释行、空的 `data:`）、空流保护、Abort 语义（用户停止 vs 超时）、120s 超时，现在各有独立用例。
- 新增 `abortSessionStream(sessionKey)`，把「标记 userStopped 再 abort」收敛到一处；页面里的停止按钮改为调用它，不再直接操作 Map 内部结构。

### B · 后端发现独立为 `lib/backendDiscovery.ts`

- 原逻辑内联在发送路径里：先试同源 `/api/health`，再按 `57356/57357/8080/3000/9090` 顺序探端口，失败静默。
- 抽出 `discoverBackend({ explicit, origin, fetchImpl })`，返回 `{ url, source }`。`file://` 与 `"null"` 来源不再发起注定失败的请求；显式配置的 URL 不发任何探测请求。
- `fetchImpl` 可注入，测试不需要起真服务。

### C · 类型下沉

- `ChatEvent` / `ChatPayload` / `UsageInfo` / `PlanInfo` / `PermissionRequest` 从 `ChatPage.shared.tsx` 移到 `lib/chatTypes.ts`，传输层不必为了命名一个 payload 去 import 一个 `.tsx`。
- `ChatPage.shared.tsx` 保留同名 re-export，现有 import 路径全部不变。

### D · 收益

| 指标 | 前 | 后 |
|---|---|---|
| `ChatPage.tsx` | 2,477 行 | 2,345 行 |
| 涉及模块 | 单体 | 4 个（页面 + 类型 + 传输 + 发现） |
| 新增测试 | 0 | **20 条**（流式 15 / 发现 5） |
| 前端测试总数 | 177 | **197** |

未动 `MessageList`（上一轮已拆）与 `Composer`：输入框与附件队列深度耦合着 JSX 与语音状态，拆它需要连同渲染一起改，留待下一批单独做。

## v0.2.0 — 第五轮审查落地：PDF 输入 / 模型主动规划 / FTS5 检索 / 多语言索引 / 资源上限 (2026-10-17)

> 依据 [docs/项目审查_2026-10-17.md](docs/项目审查_2026-10-17.md) 的只读审查结论，优先落地「链路断裂」与「工程健康」两类问题。操作系统级沙箱、可交互浏览器、前端拆分、任务级评测仍待专项批次（理由见报告）。

### A · 多模态输入：PDF 不再是死链路

- **根因**：`types.Attachment` 早就声明了 `"pdf"`，但 `openai_compat` 与 `anthropic` 的编码函数都只有 `type == "image"` 分支——PDF 被**静默丢弃**，模型回答时完全不知道有附件。
- **Anthropic 原生读取**：PDF 附件编码为 `{"type":"document","source":{"type":"base64","media_type":"application/pdf"}}`，模型可直接读正文与页面。
- **OpenAI 兼容端点**：Chat Completions 的 `file` part 支持因厂商而异，贸然发送会让整条请求 400；改为发送**可见文本说明**「附件：xxx.pdf（当前模型端点不支持内联 PDF，内容未能读取）」，让模型与用户都知道发生了什么。
- **桌面入口**：附件按钮此前是**空按钮**（无 onClick）。现接入隐藏文件选择器，支持图片与 PDF 多选；粘贴也接受 PDF；PDF 以文件卡片（图标 + 文件名）展示而非破图。
- **`read_file` 明确拒绝 PDF**：不再把二进制塞进上下文产生乱码，改为提示「作为附件发送或先转文本」。
- 新增 `Attachment.Name` 与 `Attachment.IsPDF()`；服务端契约同步 `name` 字段。

### B · 模型主动进入计划模式（Claude Code EnterPlanMode parity）

- 新增 `enter_plan_mode` 工具：模型判断需求较大/有歧义时，可自主切到只读模式，调研后输出计划，等用户接受再执行——此前只能由用户手动 `/plan`。
- 引擎在 hooks/权限之前拦截该工具（切到**更少**权限不应再走审批），切换 `gate` 并发出新的 `mode_changed` 事件。
- 桌面收到事件后直接更新模式徽章（不再回写 API）；TUI 显示系统提示。已有的「接受计划 / 放弃」确认条、接受后自动继续执行保持不变。
- 子代理调用该工具会得到明确错误，不会偷偷改父会话模式。

### C · 会话检索升级为 FTS5

- 新增 FTS5 外部内容索引 `messages_fts`（`content='messages'`，触发器同步增删改），**trigram 分词**——`unicode61` 会把整句中文当成一个 token，中文搜索等于不可用。
- `SearchMessagesFiltered` 支持 `session_id` / `role` / `from` / `to` 过滤与 `bm25` 相关性排序；短于 3 字的查询自动回退 LIKE（trigram 限制）；FTS 不可用时整体回退 LIKE，搜索永不被索引拖挂。
- 首次启动一次性 `rebuild` 回填历史消息，之后由触发器增量维护；`/api/search` 接受新增过滤参数。

### D · 后台任务资源上限

- 并发上限默认 8：超限返回可操作错误（提示用 `task_output kill=true` 结束一个），避免模型连续起构建/日志任务耗尽小内存机器。
- 保留最近 16 个已完成任务（`task_output` 仍可读），更老的自动回收——此前每个任务最多 1 MiB 缓冲会随进程寿命无限累积。
- 取消测试的等待窗口从 5s 放宽到 15s：`taskkill /T` 要走进程树，满载机器上 5s 会假失败。

### E · 多语言符号索引

- CodeGraph 从 Go + TS/JS 扩展到 **Python / Rust / Java / Kotlin / C#**（`.py/.rs/.java/.kt/.cs`）。
- Java/Kotlin/C# 的函数正则要求明确的修饰符 + 返回类型，并显式排除 `return/if/for/while/switch/catch/...`，避免把普通调用索引成定义。
- 更新了原先「`.py` 不产出符号」的断言，改为正向覆盖。

### F · 文档真源对齐

- `ICODE.md` 版本号从过期的 v0.1.0 修正为 v0.2.0。
- README 路线图与 `ICODE.md` 竞品差距节此前把 CSRF/SSRF/目录沙箱/注册表锁/密钥脱敏列为「下一阶段」，实际 v0.1.3 已全部落地——已改为「已完成」，并把真正剩余的 **bash OS 级沙箱**单列为 P0。
- 新增 `docs/项目审查_2026-10-17.md`（第五轮审查报告）。

### 未在本版完成（明确记录，不虚报）

| 项 | 原因 | 建议 |
|---|---|---|
| bash 操作系统级沙箱 | 三平台内核接口差异大，且本机无法验证 macOS/Linux；半成品沙箱比没有更危险 | 独立分支，Linux Landlock → macOS Seatbelt → Windows AppContainer 逐个验收 |
| 可交互浏览器（CDP） | 需引入 WebSocket 依赖并真机验证点击/填表 | 单独批次，保留 dump 兜底 |
| 前端巨型组件拆分 | ChatPage 2,434 行，拆分回归风险高 | 先抽 `useChatStream`/`MessageList`/`Composer`，配 10 条关键测试 |
| 任务级评测体系 | 需要真实仓库任务与验收脚本，设计成本高于代码 | 先做 5 个种子任务跑通链路，再扩到 20–30 |
| 金额级花费上限 | 需要跨会话日聚合与 UI 入口，否则是死配置 | 与设置页一起做 |
| 结构化日志 / OTel | 改动面大 | 先做本地滚动日志 + 回合 span |

## v0.1.4 — 五批次落地：技能生态市场化 / 多会话协作 / 流式健壮性 / 桌面后台任务视图 (2026-10-06)

> 依据竞品研究（Claude Code v2.1.289 / opencode v2 / Reasonix / WorkBuddy）制定五批次方案并全部落地：A 生态市场化 → B 多会话协作 → C 健壮性 → D 体验 → E 质量债。全项目 57 包测试绿。

### A · 技能生态市场化

- **技能 Category 分组**：SKILL.md frontmatter 新增 `category`（coding / office / general），市场页按分类稳定分组展示。
- **保险技能剥离**：保险话术/异议处理等 5 个垂直技能迁至 `industry-packs/insurance/`，与「开源编码助手」定位解耦（改进清单 #20）；产品决策记录于 A 批报告。
- **远程技能源**：`POST /api/skills/source/list` 探测 GitHub repo / SKILL.md 直链（marketplace.json / skills 目录自动发现），`source/install` 一键安装；`/api/skills/sources` 管理已存源（GET/POST/DELETE）。
- **零成本市场索引**：skills 包新增 GitHub 免鉴权索引（`ghAPIBase`/`ghRawBase` 可测钩子），支持 `GITHUB_TOKEN`/`GH_TOKEN` 提额。
- **`/skill-doctor` 体检**（TUI）：加载路径 / 分类缺失 / 触发词冲突逐项检查。
- TUI i18n en 段补齐历史未翻译项。

### B · 多会话协作

- **后台任务可取消**：`task_output` 的 `kill=true` 现对子代理（agt-N）同样生效（原仅 shell bg-N）；新增 `CancelAgentTask`，取消态与失败态明确区分（不再把用户取消误报为 failed）。
- **TUI `/tasks` 增强**：运行计数摘要（N 个代理 + M 条命令）+ 运行中时提示可用 `task_output kill=true` 取消。
- **团队黑板通信**（B3，默认关闭）：`team:` 多代理编排升级为两阶段——specialist 并行产出写入黑板 → reviewer 注入同侪输出评审 → leader 汇总评审结论。`TeamRunner` 依赖抽象为 `memberRunner` 最小接口，团队测试从零覆盖（team_test.go，4 用例）。默认团队 `team:review` 的 security 角色回归 specialist 以保持既有默认行为，reviewer 黑板为 opt-in。

### C · 流式健壮性

- **断流保留半截输出**：Send / continueAgentLoop 主循环收到 `EventError` 时先 `persistPartialTurn` 落盘，已生成内容非空则追加「已保留，输入『继续』可从断点接着生成」提示——断流不再丢半截回答。
- **流式超时模型修正**（openai_compat 全家 + anthropic 双修）：根因是 `http.Client.Timeout` 属**含流式 body 读取的整请求超时**，长回答 2 分钟被误杀。改为 `Timeout: 0` + `Transport.ResponseHeaderTimeout`（首字节等待保留）+ 非流式 `Chat()` 用 ctx 显式超时 + **120s 流式空闲 watchdog**（`streamIdleTimeout` 包级 var，AfterFunc → 友好错误 → `body.Close()` 解锁 scanner；done chan + atomic 防重复上报）。
- **修复 scanner 吞错**：连接中断时 `scanner.Err()` 一律上报（原 `err != nil && !eventsProduced` 条件会静默吞掉有输出后的错误）。

### D · 桌面后台任务视图（Agents）

- **后端**：`GET /api/bgtasks` 返回结构化快照（`tool.BgTaskInfo`：id/kind/status/elapsed/label/brief/tokens/tail，rune-safe 尾部截取）；`POST /api/bgtasks/{id}/cancel` 收进 Bearer token 门禁（与 /api/shell 同级防护）。shell 侧补 `cancelled` 标志，取消不再误显示为失败。
- **桌面**：新增 `/agents` 页面（Sidebar 🤖 入口）——5 秒轮询、四色状态徽章、耗时格式化、输出尾部点击展开、运行中一键取消、空态引导；三语言 i18n。
- 远程控制（`server.remote_listen` 手机页 + token 门）经侦察确认已有，未重复建设。

### E · 质量债收口

- `desktop/package.json` 增加 `pnpm.onlyBuiltDependencies: ["esbuild"]`（pnpm v10+ 默认拦截依赖构建脚本，vite 构建依赖 esbuild postinstall）；修复 description 等 3 处历史 GBK 转码乱码（`鈥?` → `—`）。
- skills `Load()` 目录内并发读取（`sync.WaitGroup`，结果按序合并，排序保持确定性）。
- 文档对齐（改进清单 #15/#17/#23）：ICODE.md 热键改 `Ctrl+Shift+Space`（代码实况）、vscode/README vsix 版本对齐 `0.22.0`、acp_design.md 状态改「baseline 已落地」。
- 巨型文件拆分（ChatPage 107KB / engine.go 112KB 等，改进清单 #2/#6）**本轮明确不做**：改动面与回归风险大于收益，留待专项批次。

## v0.1.3 — 提权端点 Token 收权：本机进程也不能再裸调 shell/config/permission (2026-10-02)

> 背景审计（docs/改进建议清单_2026-09-29.md #19）确认：CSRF/同源守卫、fetch SSRF 阻断（internal/netsec）、目录沙箱（AllowedPaths）、registry 锁、密钥脱敏**均已落地**（README Roadmap 旧条目过时，本轮已勾选）。真正残余的边界是 **G1：loopback 上任意本机进程可免鉴权调用全部 API**——包括 `/api/shell` 任意命令执行。本轮把所有「改变系统状态」的端点收进 Bearer token 门禁，**本机也不豁免**。

### 后端：13 个提权端点全部要求 Bearer token

- **新增 `requireAPITokenForMutating` 中间件**（handlers_remote.go）：GET/HEAD/OPTIONS 放行（读取类保持免鉴权），mutating 请求必须携带 `Authorization: Bearer <apiToken>`——**loopback 也不例外**。`/api/chat`、`/api/slash` 维持开放：工具层有权限门（AllowedPaths/审批）兜底，curl/CLI 冒烟便利性保留，信任模型在 CHANGELOG 注明。
- **收权名单（13 个）**：`/api/shell`、`/api/config`（PUT）、`/api/config/reset`、`/api/config/key`、`/api/config/model`、`/api/config/provider`、`/api/permission/mode`、`/api/permission/rules`、`/api/permission/allow-tool`、`/api/permission/respond`、`/api/permission/session-allow`、`/api/update/apply`、`/api/update/restart`。其中 permission/rules 是审批名单外的补充：`SetToolRule(tool, "allow")` 同样改变权限边界。
- **端口文件升级为 JSON `{"port":N,"token":"..."}`**（server.go writePortFile）：先删再写刷新 0600 权限位；token 即每启动随机生成的 32 字节 apiToken，供配套客户端（桌面/VS Code）自动取用。
- **`icode server` 打印带 token 的 Web UI URL**（`Web UI: http://127.0.0.1:<port>/?token=...`）：浏览器打开即用，无需手工拼。

### 桌面 Web UI：URL 摘取 → sessionStorage → fetch 注入

- 后端启动 URL 携带 `?token=`（bootDesktopBackend 组装，Windows WebView2 与 macOS/Linux 系统浏览器两条路径零平台特判同时生效）。
- 新增 `desktop/src/lib/authFetch.ts`：挂载前摘取 URL query 中的 token → 存 sessionStorage（F5 存活）→ `replaceState` 清理地址栏（保留 HashRouter hash；复制/分享链接不再带 token）→ patch `window.fetch` **仅对同源请求**注入 `Authorization` 头（跨域绝不外发 token）。30+ 处既有裸 fetch 调用点零改动。

### VS Code 扩展：读 JSON 端口文件 + 自动带 token

- `readPortInfo()` 解析新版 JSON 端口文件；**旧版纯数字文件向后兼容**（token 缺失则不带头，与旧后端双向兼容）。
- `backendToken` 全局 + `refreshTokenFor(port)`：每次（重新）采纳后端端口时，若端口文件属于该端口则采用其 token，否则清空（well-known 端口探测路径正确降级）。
- `httpGetJSON` / `proxyJSON` / `proxyChat` / `chatComplete` 四个请求函数统一注入 `Authorization`；`ensureBackend` 五条采纳分支全部刷新 token。

### 防回归测试与既有测试适配

- 新增 `TestPrivilegedEndpointsRequireTokenOnLoopback`（12 端点无 token 全 401）、`TestShellAllowedWithToken`（带 token echo 200）、`TestVoiceKeysNotLeaked`（voice 四项密钥不出现于 GET /api/config，补 G3）。
- 测试基建：包级 `testTokens sync.Map`（base URL → token）+ `httpDo` 自动注入 Bearer 头——30+ 处存量测试调用零改动；三个测试工厂（handlers/security/models_fetch）统一注册。CSRF 用例不受影响：evil Origin 在 sameOriginGuard 中间件层即 403，先于 handler 级 token 检查。

### 文档与运维提示

- README Roadmap 勾选已落地的安全项（G4）；`/mesh token` 输出补充轮换提示：token 为静态共享密钥，怀疑泄漏时直接替换 `~/.icode/mesh.token` 并同步对端（G2 的文档级缓解，轮换机制留待后续）。
- 验证：`go test ./...` 52 包全过；desktop tsc + 164 测试全过；vscode tsc 通过；真机验收（无 token POST /api/shell → 401，带 token → 200，桌面 `!` 命令与设置页无感）。

## v0.1.2 — TUI 输入错位/乱码根因修复 (2026-09-18)

修复「在输入框打字时，上部内容区轮流出现文字和乱码」的完整根因链（证据：`~/.icode/screen-dump.txt` 外部写入检测 + `cli.log` IME 漏字母），以及实测反馈的「Delete 键/鼠标滚轮有时乱码」二级根因。

### 根因修复

- **CLI 回归控制台子系统（根因①）**：`build.bat` 去掉 `-H windowsgui`。GUI 子系统进程即使继承了 console 句柄，conhost/ConPTY 也不把它注册为正常控制台客户端——**中文 IME 组合通道断裂**：拼音字母（q、[）直接漏进 stdin（乱码①），IME 上屏串被 conhost 旁路直接写进 console buffer（screen-dump row 9 的 `w^¿w^¿^¿好，还这？` 即外部写入，文字跑到内容区），antiPoison 周期重绘清掉又重现 = **"轮流出现"**；编码损坏字节（`�`）= 乱码②。双击 `icode.exe` 现在由 Windows 自动开终端窗口跑 TUI（期望行为）。桌面版 `desktop_only` 构建保持 windowsgui 不变。历史教训回环：v0.53.x 曾因同样问题改回控制台子系统，后被"双击不闪黑窗"需求覆盖——本次在 ICODE.md 固化"勿加 -H windowsgui"约定，并新增**启动自检**（`cmd/subsystem_check.go`：`debug/pe` 检测自身 PE 子系统，GUI 构建启动 chat 时弹醒目警告 + 修复命令，诱饵二进制端到端实测通过）。
- **键泵转义序列重组（根因②，Delete/滚轮乱码）**：此前 keyPump 逐字节转发，`handleKey` 靠 10ms 超时猜"ESC 后是否有后续字节"。ConPTY 管道拆包或负载延迟使后续字节晚到时，ESC 被误判为孤立 Esc，**序列的剩余可打印部分（`[3~`、`[<64;103;15M`）被当文字插进输入框** = Delete/滚轮偶发乱码。重构为**双 goroutine 字节管道**：`rawBytePump`（唯一读者，原始字节→带缓冲 `byteCh`）+ `keyPump`（消费 byteCh，`pumpEscape` 在泵层把 ESC 序列**重组为原子整包**再派发）。bufio 无超时读，channel select 有——这正是拆泵的意义。附带修复：**X10 鼠标坐标字节（col+32/row+32 ≥0x80）不再过 UTF-8 解码器**（旧实现吞字节 = 宽终端右侧滚轮失灵/吞输入）；ESC 后紧跟 IME 汉字（requeue 路径）不再误判 Alt+<字节>。重组超时/超长时整包回落（与旧逐字节行为等同，永不吞字节）。
- **流式/权限提示的序列消费端修复（根因③，"对话生成时滚滚轮输入框出现乱码"+权限误触高危项）**：根因②把序列重组为原子整包交付，但两个**消费端**只认单一形态——`drainStream`（流式期间）只识别 `ESC [ A`（↑召回队列草稿），其他序列读到第二个字节非 'A' 即丢弃，**剩余可打印尾（滚轮坐标 `64;103;15` 等）经 handleQueueKey 逐字插进输入框**；`PromptPermission`（权限提示期间）更是把 `ESC` 直接当 deny，而后续**坐标数字撞决策键**——滚轮报告的行/列坐标个位为 '1'/'2'/'3' 时分别触发 Allow/AllowAll/Deny，**滚滚轮可能静默授予工具权限**！修复：新增共享 helper `swallowCSI(ch, c2)`（X10 特判吞 3 原始字节 / final 字节 0x40-0x7E 直收 / 参数字节循环至 final，截断返回 0）+ `readRuneTimeout(ch, d)`；drainStream 的 `[` 分支整体吞序列（保留 ↑ 召回语义）、新增 `O` 分支（SS3 final 字母不再泄漏）；PromptPermission 的 Esc case 用跟进超时区分**序列**（整体吞掉继续等待）与**孤立 Esc**（仍 deny，语义不变）。
- **拆帧窗口修复（根因④，F12 取证定位：inputBuf 出现 `64;34;29M`×18）**：ConPTY/WT 会把一个滚轮事件**拆成两次写入且间隙可超 15ms**（复现形态：`ESC[<` + 40ms + `64;34;29M`）。泵层 15ms 重组窗口超时 → pumpEscape **回落只发半个序列**；消费端 swallowCSI 的 10ms 窗口 < 拆帧间隙 → 接不住晚到的尾段 → 坐标数字被 handleQueueKey 逐字插入 inputBuf（= F12 dump 里的乱码铁证）。同理，间隙超过 30ms 首字节窗口时整包退化为**孤立 ESC**——drainStream 10ms 判定"用户按了 Esc" → **流被幽灵中断**（cli.log 里 4 条用户从未按过的 drain 站点 ESC 记录）。修复：泵层 `escAggSeqWait` 15→40ms（吸收常见拆帧，整包路径零开销——窗口只在字节饥饿时生效）；新增 `escSwallowWait` = 100ms（**必须 > 泵层窗口**，泵回落后的尾段仍在窗口内被接住）用于 swallowCSI 参数循环/X10 坐标读取/drainStream 的 u/c2 读取/PromptPermission 序列吞咽；孤立 Esc 首字节判定仍为 10ms（按键手感不受影响）。新增 `repro_wheel_test.go` 五变体复现矩阵：整包/拆帧 × 流式/主循环 + ESC 单发 60ms（幽灵中断）——修复前变体 B 直接复现 dump 乱码形态，修复后全过。
- **状态栏重复渲染与底部空行（根因⑤，F12 取证：row 35/36 两帧 statusLine 残留）**：三个叠加缺陷。① **topRow 公式多减了 aux 行**——aux（ctx bar/thinking/queue）实际画在顶边框**上方**（借 inputRows 预留行），公式却把 ctxRows/qRows/thinkRows 也从 topRow 里减掉，等于整个输入框被每个 aux 行**抬起一行**：ctx 已知时状态栏浮在 H-1、最底行永久空白，且 aux 出现/消失时状态栏在 H↔H-N 之间**跳变**，旧位置无任何代码清理（增量 lastFrame diff 只覆盖会话区）——F12 dump 实锤：row 35（含 $cost 旧帧）与 row 36（含 [mode] 旧帧）两帧 statusLine 残留、row 31 残留旧 contextBar（`100% left`）。② **布局伸缩时"归还行"永不清**：contentRows 变化使 lastFrame 重置（全空），但会话区**空行**的 diff 判定 `""==""` 不重画——旧 prompt 内容钉死在借给过 prompt 块的行上。③ **statusLine 与 contextBar 双渲染 ctx%**。修复：topRow 锚底 `H - statusRows - len(visLines) - 2 + 1`（aux 借 inputRows 预留行）——**状态栏永远贴 H**、aux 开关不再引起位置跳变；drawInputBox 每帧先**全清 prompt 块区域**（clearTop..H 每行 `\x1b[N;1H\x1b[K`，约百字节开销）再绘制；布局变化（contentRows 变）时 render() 在帧首发 `\x1b[2J` 强制全量重画（与 resize 同机制，单次 flush 备用屏内无闪烁）；drawSearchBox 同步修复（旧 bottomRows 算法同样浮空一行且无清区）。

### 状态栏重设计（对标 Claude Code + opencode 取长补短）

- **左右分区布局**：旧版 13 种要素挤一行（title·mode·model·skill·branch·PR·security·tokens·ctx·cache·cost·todo·tool·bg·elapsed），72 列终端下右缘硬截断把 cost/todo/elapsed 切掉。重构为两区：**左区身份/工作**（`[mode]` · ⚙tool · ◑todo · 📎title · ⎇branch · PR · 🧩skills · 安全徽章 · ⚡bg）、**右区用量**（`●model` · $cost · ▸tokens · cache% · ⏱elapsed），中间 pad 到终端边缘。
- **窄终端智能裁剪**：放不下时按优先级**丢尾段**（PR → 🧩 → 安全徽章 → … → elapsed → notice），**mode/model/cost 永不丢**——窄屏丢徽章不丢关键信息；极窄兜底 fitVis 硬截断。
- **ctx% 去重**：上下文百分比从 statusLine 移除，`contextBar`（输入框上方进度条）专属——消除同一信息双渲染。
- 实现：`statusParts()`（锁内收集左右段，段序即丢弃优先级）+ `layoutStatusLine(W, left, right)`（纯函数布局，宽尾先丢、head 保底）。

### 界面全面中文化 + 菜单式设置 + 鼠标开关（2026-09-25 第二批）

- **contextBar 仪表盘渐变条**：`▓▓▓░░░░░░ 42% left` → `上下文 ██████▌░░░ 58% 剩余`——10 格渐变（满格 `█` + 八级部分块 `▏▎▍▌▋▊▉` 按余量渐变 + `░` 空格），中文标签走 i18n（`ctx.label`/`ctx.left`），阈值色保留（绿<60/黄<85/红≥85）；用量>0 恒显 sliver。
- **全界面简体中文化**（i18n 三表 zh-CN/zh-TW/en 同步补 key）：欢迎页（`Welcome back!/Model:/Provider:/Mode:/CWD:/Context:/Cache:` → `欢迎回来！/模型:/服务商:/模式:/目录:/上下文:/缓存:`，Tips 面板全中文）；**mode 徽章中文化**（`modeLabel()` 映射：plan→计划、agent→智能体、yolo→全自动、auto→自动、ask→问答——状态栏/欢迎页/设置面板/cycleMode notice 全走映射）；状态栏 `N% cache`→`缓存 N%`、`⚡N bg`→`⚡后台 N`、`⏱ 1m23s`→`⏱ 1分23秒`；thinkingBar `tok/s`→`tok/秒`、`12s`→`12 秒`；`/mode`/`/plan`/`/provider`/`/config set` 反馈 `Mode -> plan`→`模式 → 计划`（core/slashui 同步）；`[Multiline ON]`→`✓ 多行输入已开启`；`input.hint`（输入框暗提示）英文残留修复；设置面板值显示本地化（`zh-CN`→`简体中文`、`dark`→`深色`、`agent`→`智能体`——`langName()/themeName()` 映射，语言名按各自语言显示为 i18n 惯例）。
- **菜单式设置（opencode 风格）**：`/config`（无参）直接打开设置菜单面板（原设置清单挪到面板"高级配置…"行 + `/config set` 保留）；面板交互升级——**←→ / Enter 面板内直接切值不关闭**（模式 auto→plan→agent→yolo 循环、语言 zh-CN→zh-TW→en 循环、主题 深色↔浅色，切值即时生效：TUI 字段 + 后端 OnSetMode 同步 + persistSetting 持久化 + 面板快照同步刷新）；行结构加 `kind` 字段统一路由（model 行 Enter 开模型选择器，凭据行走 configDump，导航边界与行数同源不漂移）；面板 hint 走 i18n。
- **鼠标开关 `/mouse`**：`setMouseTracking()` 仅切换 ?1000/?1006 鼠标追踪（**括号粘贴 ?2004 不动**，大粘贴不受影响）；关=恢复终端原生拖选，开=点击定位/滚轮/滚动条/工具卡折叠/右键粘贴全套交互；`mouseOn` 字段 gate **动作不 gate 解析**（handleMouse 恒解析消费 SGR 字节防泄漏，动作层判断——测试实证：gate 放入口会泄漏 `64;34;29M` 到输入框）；`New()` 构造置 true（零值安全）；帮助面板新增 `Shift+鼠标拖动` 选择文本说明 + `/mouse` 条目。
- **/mouse 持久化 + 深层英文清尾**：`config.TUI.Mouse *bool`（nil=默认开），`/mouse` 切换即 `persistSetting` 记住、重启保留；Run() 改按 config 态启用（不再硬覆盖）。深层英文清尾 9 处：`Not enough messages to compact.`→中文、`Export failed:`→`导出失败:`、`git diff:`→`git diff 失败:`（TUI+slashui 两处）、`staged edits: /review...`→中文、窄终端 fallback `Welcome to iCode`→`欢迎使用 iCode`（2 处）、slashui `Model ->`→`模型 →`。
- 测试适配：欢迎页断言中文化（TestWelcomeAdaptive/TestWelcomeScreen）、状态栏断言 `[智能体]`（TestStatusBarAnchoredToBottom/TestStatusPartsZonesAndNoCtx）、渐变条断言改"上下文"标签（frameRowRe 只捕获行首 SGR 段，`░` 在第二段——探针实证后改用首段标签定位）、滚轮测试补 `mouseOn: true`；52 包全过。

### 状态栏思考滑块（opencode 同款，2026-09-25 第三批）

- **生成中动画**：最底行状态栏左区（模式徽章后）新增 4 格渐变滑块在 10 格暗色轨道上**来回扫描**（三角波 ping-pong，80ms/帧，由既有 33ms 流式渲染循环驱动，零新定时器）；槽宽恒定 10 格——**零布局抖动**（只动块位置不动槽宽）；渐变双通道：颜色 青→浅青→紫→洋红（`36m`→`38;5;81m`→`38;5;141m`→`35m`）+ 字符密度 `░▒▓█`——**无色模式退化为纯密度渐变**依然可读；轨道底 `·` dim；非 streaming 自动隐藏；窄屏可被 layoutStatusLine 按序裁剪（装饰性段，可接受）。
- 实现于 `render.go` `thinkingSlider()`（statusParts 锁内快照调用），输入框上方 thinkingBar 不动；turnStart IsZero 容错（帧 0 起步）。
- 新增测试 `TestThinkingSlider`（槽宽恒 10、帧 0/1 左缘推进、帧 6 右缘/帧 7 回弹 ping-pong 边界、无色零 SGR）+ `TestThinkingSliderInStatusBar`（idle 无滑块、streaming 左区 left[1] 恰在徽章后、全帧状态栏仍锚底 H 不被滑块顶起）；52 包全过。

### 滑块改版粗杠滑线 + 上下文百分比化（2026-09-25 第四批）

- **滑块改版**（风哥审美拍板：opencode 视觉语言同款）：`░▒▓█` 四色渐变块+`·` 点轨 → **`━` 粗杠在 `─` 细线轨道上滑行**——单色青、粗细对比、低调内敛；几何 10+4 → **14 格轨道 + 3 格粗杠**（span 11，ping-pong 80ms/帧不变，零新定时器）；无色模式靠 `─`/`━` 字形对比仍可读；槽宽恒定 14——零布局抖动特性保留。
- **上下文百分比化**（opencode 同款：右下角裸百分比）：删除输入框上方**整行渐变 contextBar**（`上下文 ██████▌░░░ 58% 剩余`）——提示块整体**省出一行**给会话区；上下文状态唯一归属地 = **状态栏右区**（token 流之后）：`58%` 裸百分比，阈值变色 **<50% 绿 / 50–80% 黄 / ≥80% 红**（opencode 风格，比旧 60/85 阈值更早预警）；thinkingBar 里的重复 context% 同步删除（`⠋ 正在生成… 32% 12s` → `⠋ 正在生成… 12s`）——同一信息**零双渲染**。
- **联动清理**：`contextBar()` 函数删除；`drawInputBox`/`drawSearchBox` 的 ctx 行预留与绘制删除；`render()` inputRows 与 `convHeight()` 的 ctx 减行删除；i18n 三表 `ctx.label`/`ctx.left` 键删除（zh-CN/zh-TW/en）。
- 测试联动 7 处：`TestThinkingSlider`（新几何 14+3、帧 0/1/11/12 断言）、`TestThinkingSliderInStatusBar`（`━━━` 断言）、`TestStatusBarAnchoredToBottom`（ctx case 改断言状态栏含 `45%`——frame 原文断言，避开 frameRowRe 只捕行首 SGR 段的坑）、`TestRenderLayoutShiftWipesScreen`（frame3 布局位移触发源 ctx 行→streaming 思考行）、`TestDrawInputBoxClearsBlockRows`（clearTop 重算：think 6/top 7/bottom 9/status 10）、`TestStatusPartsZonesAndNoCtx`→`TestStatusPartsZonesAndCtxPct`（百分比断言反转：右区必须含 `50%`）、`TestClaudeStyleRender`（`█/░` 条与 `89% 剩余` 断言→`11%` 用量百分比）；52 包全过。


### 渲染层九处加固（对根因的纵深防御，防同类问题复发）

  - render() 写入循环加**行宽兜底截断**（fitVis，感知 ANSI/CJK）——任何超宽行（表格/长工具名/补全描述）触发终端 DECAWM 自动换行都会把整屏布局推乱。
  - render() 的 inputRows **补算 statusRows + thinkRows**——旧公式与 drawInputBox 的 topRow 不一致，streaming 时 spinner 直接画在正文上。
  - drawInputBox 的 thinking/ctx/queue 行序理顺为从边框向上紧密堆叠（旧公式 ctx 画在 thinking 上方且中间留空行）。
  - Markdown 表格列宽按可用宽度**比例收缩 + 超宽单元格截断 + 极窄终端丢尾列**（旧实现 5 列可达 166 列宽）。
  - 自动补全/工具卡头行/设置面板全部限宽；设置面板 padding 从 `len()`（字节）改 `visibleWidth`（中文对齐）。
  - **数据竞争修复**：handleKey/vim/历史/搜索等 80 处对 `inputBuf`/`cursor` 的无锁写统一收拢到带 `t.mu` 的 `setInput`/`moveCursor`（与 33ms 定时渲染 goroutine 的撕裂读 = 偶发乱码）。
  - 设置面板渲染后光标驻留面板内并隐藏（旧版光标停在内容区，conhost ECHO/IME 落点错位）。

### 测试

- 新增 `render_layout_test.go`：帧不超宽（5 宽度×超宽夹具）、输入框与内容区不重叠（5 状态组合）、补全限宽、表格限宽、**状态栏贴底矩阵（4 aux 组合：状态栏恒在 H 行、底边框恒在 H-1、ctx bar 恒在框上方）**、**布局变化全清屏（4 帧序列：首帧全量→增量→ctx 出现触发 2J→增量）**、**drawInputBox 清区（clearTop..H 每行清行序列全覆盖）**、**layoutStatusLine 分区裁剪（宽/中/窄/空四档：宽满铺、中丢尾保 head、窄兜底截断、空不 panic）**、**statusParts 分区归属 + ctx% 去重**。
- 新增 `keypump_test.go` 20 例：泵层 11 例（Delete 整包/拆包重组、SGR 滚轮整包、X10 大坐标直通、孤立 Esc、Alt+key、Esc 后紧跟汉字、IME 突发、conhost 扩展键、bracketed paste 开头、SS3 方向键）+ 消费端 9 例（drainStream：滚轮 SGR/X10 不泄漏不误中断、SS3 不泄漏、滚轮后孤立 Esc 仍可中断；PromptPermission：滚轮数字不误触决策、滚轮后真实按键仍生效、孤立 Esc 仍 deny；swallowCSI：6 形态序列单测 + 截断返回 0）；`pump_test.go` 7 例适配双 goroutine 结构（OneByteReader 逐字节拆分验证不误判）。
- 新增 `repro_wheel_test.go` 五变体复现矩阵（F12 取证驱动）：滚轮整包/拆帧 40ms × 流式(drainStream)/主循环(handleKey) + ESC 单发 60ms 幽灵中断——修复前"流式+拆帧"直接复现用户 dump 的 `64;34;29M` 乱码形态。
- 新增 `cmd/subsystem_check_test.go` 2 例。
- Go 全仓编译 + vet + 测试通过（52 包）。

## v0.1.1 — 对标落地六项 (2026-09-17)

基于 08-29 对标差距报告的核验结论（11 项中 9 项已落地、2 项缺失）与 4 项新识别体验差距，本轮全部补齐：

### TUI（对标 Claude Code）

- **bash 实时输出（LiveTail）**：`tool_progress` 事件不再被折叠卡吞掉——工具运行中在工具卡片下方滚动展示**尾部 5 行**实时输出（`⎿ …` 前缀 dim 样式），bash 完成后由完整结果接管。进度与结果改走独立 `LiveTail` 字段（64KB 尾部截断、不进会话内容），**修复进度+结果重复拼接 bug**。
- **任务完成响铃**：一轮对话耗时 ≥30s 且结束时输出 `\x07` 终端铃声（长任务切走不漏看）；`/bell` 命令开关并持久化，默认开启。
- **`/share` 单文件 HTML 分享**：会话导出为自包含 HTML（内嵌深色主题样式 + chroma 代码高亮），用户气泡/助手块/思考过程/工具卡片分层呈现；escape-first 防 XSS、外链协议白名单（http/https/mailto）；输出至 `~/.icode/shares/` 并附 OSC 8 可点击路径。`/export` 保留 Markdown 语义不变。
- **`/replay` 检查点时间轴**：`checkpoint` 列表 overlay（新→旧带步号），Enter 查看单步 diff，`r` 两次确认回滚到任意检查点（预览改动后执行），Esc 关闭；行模式降级为纯列表。
- **`icode doctor` 启动性能基准**：Bootstrap 分 7 阶段打点（config/storage/providers/engine/skills\/teams\/hooks/updater/scheduler），doctor 输出各阶段耗时表（≥500ms 标 ⚠️）。本机实测**冷启动共 38ms**。

### 桌面版（对标 Reasonix 任务审查流）

- **任务审查条（ChangedFilesBar）**：一轮对话中使用文件修改工具（write_file / edit / search_replace）后，在助手消息下方内联渲染审查条——改动文件 chips（basename + 悬停全路径，>6 个折叠计数）+「查看 diff」（复用检查点 DiffViewer）+「回滚本轮」（一步检查点还原，确认后自动收起）。三语（zh-CN / zh-TW / en）完整接入。

### 其他

- 版本号三端统一升 **0.1.1**（`version.go` / `desktop/package.json` / `vscode/package.json`）。
- 测试：Go 全仓 61 包通过（新增 LiveTail×4、Bell×1、Share×4、Replay×3、BootTimings×2）；桌面 vitest 105 例通过（新增 ChangedFilesBar×6：路径提取映射、chips 渲染、+N 折叠、diff 打开、回滚清标签、取消保留）。

## v0.1.0 — 版本基线 (2026-09-15)

### 本版变更

- **移除 UI 版（simpleui）**：删除 `main_ui.go`、`cmd/simpleui_windows.go`（132KB）、`cmd/simpleui_stub.go` 及 CI 独立构建作业。产品聚焦 **CLI（TUI）+ 桌面版（WebView2）+ VS Code 扩展** 三端形态，双击 `icode.exe` 保持进入增强 TUI。
- **版本号统一归零**：`version.go`（原 0.53.8）、`desktop/package.json`（原 0.2.0）、`vscode/package.json`（原 0.22.0）统一为 **0.1.0**。
- **CLI 打磨（对标 Claude Code）**：
  - `icode --help` 全面中文化并修正过时描述（"Electron" → WebView2 桌面版 + VS Code 扩展；口径统一为 14 家内置提供商）。
  - `icode version` 增加平台信息（`windows/amd64`）与配置文件路径。
  - `icode doctor` 增加环境诊断头（版本/平台/配置路径/默认模型），非 `--verbose` 时静音 bootstrap 进度日志，输出干净可解析。
  - 全部子命令 Short/Long 描述与 persistent flags 统一中文。
  - `icode desktop` 帮助修正为实际行为（双击默认进 TUI，桌面需显式命令或 icode-desktop.exe）。
- **桌面版打磨**：
  - BootSplash「正在启动…」、更新检查「当前版本/新版本可用」文案接入 i18n（zh-CN / zh-TW / en 三语）。
  - 关于页增加开源协议（Apache-2.0）、源码仓库与问题反馈链接。
- **修复：legacy conhost 下「输入文字跑到上方空白区」**（cmd.exe / PowerShell 传统窗口）：
  - 根因一：conhost 的 ANSI 绝对定位以**屏幕缓冲区**（默认 9001 行）为坐标系，而尺寸测量返回**视口**（约 30 行）——整帧内容画进滚动历史，物理光标悬在屏幕外，按键回显/IME 组字全部错位。现进入全屏 TUI 时把缓冲区压缩到视口高度（微软全屏控制台标准做法），坐标系归一。
  - 根因二：旧逻辑会把用户终端强制拉伸到 120×36（`SetConsoleWindowInfo` 失败时留下 236 行缓冲区 + 原视口的错位组合），且 conhost 在 resize 事件后会部分重置控制台模式、复活 ECHO 位。现**不再改动用户终端尺寸**（对齐 Claude Code），并以 150ms 周期重申 raw 输入模式（ECHO/LINE 关闭）。
  - 兜底：启动时检测输出端 VT 处理是否真正启用；不可用（Win10 1511 前的老 conhost）时自动降级为行模式——朴素但文字永不错位，不再全屏乱码。
- **TUI 输入框对标 Claude Code 二轮细化**：
  - **圆角边框输入框**：`╭─╮ / │ / ╰─╯` 全宽圆角框取代 `❯ ` 裸提示符，`[MULTI]` 模式提醒嵌入顶边框（框标题式样，不再挤占内容宽度），dim 配色与工具框视觉统一。
  - **横向滚动**：超长输入行以光标为锚点窗口化显示（右侧留 4 列余量 + `…` 前缀），打字越过行尾不再"盲打"——修复旧行为截尾后新字符不可见的问题；非光标行尾部锚定。
  - **终端标题**：进入 TUI 时设置 `icode · <目录>` 标签/窗口标题（OSC 0），退出恢复；对齐 Claude Code。
  - **`\` 续行**：行尾反斜杠 + Enter 插入换行而非提交（Claude Code 同款），长提示词拆行无需记住 Ctrl+J。
  - **占位提示轮换**：空输入时随机展示一条 "Try …" 风格操作建议（进程内固定，不闪烁）。
  - 翻页/置顶滚动步进与边框高度对齐（convHeight 基准 -4 → -6）。
- **文档整合**：CHANGELOG 浓缩为 0.1.0 基线；历史版本与审查报告归档至 `docs/archive/`；README 中英文版重写。

### 功能基线（整合自历史版本）

#### 多模型接入
- **14 家内置 LLM 提供商（60+ 模型）**：DeepSeek、智谱、Kimi、火山方舟、腾讯混元、华为盘古、SCNET、NVIDIA、Ollama、OpenRouter、Anthropic、Agnes、SenseNova + 任意 OpenAI 兼容端点（openai_compat，50+）。
- **一键自动更新模型**：三阶段更新管线（API 获取 → 内置元数据富化 → llms.txt 文档补充）；Diff 检测新增/下架，连续 2 次缺失才标记下架（防抖动误判）；刷新结果跨端通知。
- **厂商实时模型获取**：13 家厂商 `/models` 实时拉取 + 勾选启用（`EnabledModels` 过滤器）；清单为「厂商实时 + 内置目录 + 用户自定义」三方并集；非对话模型（embedding/语音/图像/审核）自动过滤；厂商自报上下文窗口与最大输出自动生效。
- **每模型生成参数覆盖**：temperature / top_p / max_tokens 按模型配置并真正下发（含显式 0），子代理继承；`/api/config/model` 与 `/api/config/key` 职责分离。
- **智能路由三级**：`keyword`（关键词）→ `embedding`（本地零 token 语义分类，默认）→ `llm`（最高保真，失败回退）；只增不减设计（置信度不足回退基线）。

#### 缓存优先 Token 优化（核心优势，最高节省 94%）
- **不可变前缀**（system prompt + 工具定义）+ **仅追加日志** + **易失草稿区**；DeepSeek 字节稳定前缀，Anthropic `cache_control` 标记。
- **五层压缩管道**（全活）：Snip（空轮滤除）→ Dedup（工具输出去重）→ Microcompact（跨轮折叠）→ Context Fold（早期消息摘要）→ Budget（硬性上限：read 50K / bash 30K / grep 20K / 全局 200K，头尾保留中间省略）。
- **技能懒加载**：不可变前缀只放紧凑索引，`use_skill` 工具按需拉取正文进易失区——技能数量与缓存命中率解耦。
- **多模态附件淘汰**：新用户轮只保留最近 2 个附件，更旧替换为 ~30 token 占位符；附件感知 token 估算（base64 字节数 ÷750）。
- **可视化**：TUI `/token` 命令 + 桌面 TokenBar「🪙 已节省」+ 分析页全局/会话双 Tab（按日趋势，落库 `session_stats`）。

#### 工具系统（38 个内置工具）
- 文件与命令：bash（含 `run_in_background` 后台任务）、read_file、write_file、edit、search_replace（SEARCH/REPLACE 块 + staged diff）、grep、glob、ls、disk_cleanup（跨平台）。
- 代码智能：code_search（CodeGraph 符号索引，懒构建）、LSP 诊断（项目语言自动探测，文件改后注入编译错误）。
- 智能体：task 子代理 + 多智能体团队（`team:<name>`，内置 team:review）；并行工具执行（只读并发 ≤4，写类串行）。
- 多模态：image_gen / video_gen（OpenAI 兼容后端）、voice 语音转写（百度/智谱/讯飞）、browser、computer-use。
- 交互：ask_user_question、ask_user_form、todo。
- **MCP 客户端**：JSON-RPC stdio + SSE 传输，工具自动注入（`mcp_<server>_<tool>`）；WorkBuddy 桥接（自动导入 `~/.workbuddy/mcp.json` + 技能目录互通）；信任模式（ask / readonly）强制执行。

#### 对话引擎
- 流式事件推送（text / thinking / tool_use / tool_progress / permission / system / done / error）；默认最多 25 轮工具循环（`tools.max_tool_rounds` 可配）。
- **续轮健壮性**：限流重试（消费 `Retry-After`）+ 备用模型降级 + CacheTTL 全程生效；doom-loop 熔断（per-session 隔离）；截断恢复。
- 生命周期 Hooks（15 种事件，`PreToolUse` 可阻断）；Headless JSON 输出（`--output-format json|stream-json`，CI 可用）；双层 Memory（项目 ICODE.md + 用户 `~/.icode`）。

#### 三端体验
- **CLI / TUI**（对标 Claude Code）：双栏欢迎屏（ASCII Logo + Tips）、输入补全（斜杠命令 + N-more 分页）、Ctrl+R 历史搜索、Shift+Tab 切模式、状态栏（模型/模式/上下文/todo/git 分支/回合计时）、思考过程动画、权限审批条、语音输入。
- **桌面版**（对标 WorkBuddy/Claude Desktop）：WebView2 原生窗口（Windows）/ 系统托盘 + 浏览器（macOS/Linux）；全局热键；多标签会话 + 工作区（跨路由持久化）；分屏对话 + Git 工作台；技能市场（内置 catalog + 本地导入）；Token 节省仪表盘；自动化模板库；首跑向导；开机自启/端口配置；自动更新闭环（检查/一键更新/重启）。
- **VS Code 扩展**：侧栏聊天 WebView（流式回复 + 工具卡片 + 权限批准）；选中代码右键询问/解释/优化；状态栏后端健康指示；binPath/serverPort/autoStart 配置。
- **ACP 协议**：stdio JSON-RPC 服务端（Zed / Neovim 等编辑器接入）。

#### 安全与隐私
- 4 级权限模式（Plan / Agent / YOLO / Auto）+ 分类器 + AllowedPaths 沙箱；分级授权兜底（连续拦截自动退回手动模式，`permission.strike_threshold`）。
- 6 级隐私脱敏（本地处理 → 脱敏 → 本地大模型 → 代理模式）；密钥 DPAPI 加密（Windows）/ 跨平台兜底。
- HTTP 服务仅 loopback 绑定 + 同源校验 + Host 守卫；SSE 无界写（长回合不被硬超时斩断）+ 心跳。

#### 生态与工程
- **技能系统**：SKILL.md 格式 + 懒加载索引 + 市场分发（安装/卸载/导入）+ WorkBuddy 互通。
- **知识库 RAG**：本地文档检索，IDF/BM25 加权排序。
- **调度器**：RRULE 秒级定时 + 模板库 + 执行历史 + 闲时任务（`/idle` 跨午夜窗口）。
- **办公文档**：零依赖生成 docx / xlsx / pptx（OOXML）。
- **72+ 斜杠命令**（TUI 与桌面共享 slashui 层）：`/help` `/model` `/mode` `/session*` `/rewind` `/checkpoint` `/share` `/replay` `/token` `/cost` `/usage` `/preset` `/zen` `/goal` `/kb` `/lsp` `/mcp` `/agents` `/skills` `/teams` `/hooks` `/bug` 等。
- **国际化**：zh-CN / zh-TW / en 三语完整覆盖（TUI + 桌面 + CLI 帮助）。
- **会话持久化**：SQLite（WAL + busy_timeout）；跨端共享同一历史；软删除回收站；摘要/lite-resume/预算护栏。
- **自更新**：跨平台资产映射 + magic 校验 + 原地换二进制 + 重启；CI 多平台构建（桌面 GUI 原生 runner CGO + 无界面 CLI 纯 Go 交叉编译，11 个资产自动发布）。

### 验证

- `go build ./...` / `go vet ./...` / `gofmt -l` 全部通过；`go test ./...` 全绿。
- 前端 `tsc --noEmit` 零错误；`vitest run` 99 项全部通过。
- `icode version` / `icode doctor` / `icode --help` 实际输出核验。

---

## 历史版本

v0.2.0 – v0.53.8 的完整更新日志（约 2100 行）已归档至 [docs/archive/CHANGELOG_HISTORY.md](docs/archive/CHANGELOG_HISTORY.md)。

历次对标审查报告已归档：

- [对标差距分析（2026-08-11）](docs/archive/对标差距分析_2026-08-11.md)
- [对标差距分析（2026-08-29）](docs/archive/对标差距分析_2026-08-29.md)
- [项目审查（2026-08-31）](docs/archive/项目审查_2026-08-31.md)
- [项目审查（2026-09-06）](docs/archive/项目审查_2026-09-06.md)
