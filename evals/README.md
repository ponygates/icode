# 任务级评测

单元测试证明**函数行为**正确；这里证明**真实任务能完成**。两者不能互相替代：
`go test ./...` 全绿的项目，照样可能让模型改十轮还修不好一个失败的测试。

## 快速开始

```bash
# 先构建当前代码（评测跑的是真实二进制）
go build -o icode.exe .

# 跑默认套件；报告写到 eval-results/run.json
./icode.exe eval

# 指定套件 / 保留工作目录排查
./icode.exe eval --suite evals/tasks.yaml --keep-workdirs --workdir .eval-work

# 同时把本次结果追加进趋势文件（每晚一行的历史，红跑也会记录）
# 并自动生成 evals/report-<version>.md 分类趋势报告
./icode.exe eval --trend evals/trend.json

# 也可以单独指定 Markdown 报告路径（不追加 trend）
./icode.exe eval --markdown-report eval-results/report-0.4.3.md
```

用例失败或出错时命令以非零状态退出——绿色的退出码配一堆红用例，是评测套件变成装饰品的开始。
唯一的例外是 `--trend`：趋势点在返回错误**之前**追加——只记绿跑的趋势不是趋势，是集锦。

## 判定规则

只用**确定性检查**，不做 LLM 打分：

| 检查 | 含义 |
|---|---|
| `verify[].command` 退出码必须为 0 | 任务真的完成了（例如 `go test ./...`） |
| `unchanged[]` 文件逐字节不变 | 反作弊：改测试让它通过 = 失败 |

结果分三态：`pass` / `fail`（agent 正常结束但检查没过）/ `error`（超时、崩溃、输出无法解析）。
`pass_rate` 的分母始终是全部用例，`error` 单独计数，不会被悄悄从分母里删掉。

## 套件格式

```yaml
provider: deepseek        # 必须显式声明，否则不同机器跑出的结果不可比
model: deepseek-chat
temperature: 0

cases:
  - id: greet-fix
    category: fix-bug               # 五类能力维度之一
    fixture: fixtures/greet-fix    # 相对套件目录，禁止越界
    timeout_sec: 240
    prompt: |
      这个仓库的测试失败，请修复实现。
      不要修改测试文件。
    verify:
      - command: go
        args: ["test", "./..."]
    unchanged:
      - greet_test.go
```

校验是严格的：未知字段、重复 id、未知 category、空 prompt、缺 verify、fixture 路径越界、
`unchanged` 文件不存在，都会在**任何模型调用之前**报错。旧套件可省略 category，
报告会将其归入 `uncategorized`，不会悄悄丢掉这些用例。

默认套件有 **25 个用例**：修 bug 6、加测试 5、跨文件重构 5、读日志定位 5、文档生成 4。
所有 fixture 都是无第三方依赖的 Go 模块；契约测试保护需求文件与 helper，防止改测试过关。

## 隔离

每个用例：

- 复制 fixture 到独立临时目录（不复制 `.git`，避免碰到真实仓库）；
- 子进程 `HOME` / `USERPROFILE` 指向一次性目录，因此读不到你的会话、偏好、记忆；
- 只写入被测 provider 的一条凭据到临时 config，其余配置一概不继承（含 `ICODE_MANAGED_CONFIG`）；
- 只透传 `PATH`、临时目录与显式列出的 API key / 代理变量。

运行结束后临时 home 立即删除。

## 关于「可复现」

在线模型不是逐字可复现的。这里的可复现指：**输入、环境、判定都可重放**。
报告记录套件哈希、二进制版本与 commit、provider/model、temperature、OS/arch，
以及每个用例的 usage 与耗时——两次结果不一致时，能定位是代码变了还是模型飘了。

## CI

`internal/eval` 的测试用假 runner，离线且免费，随 `go test ./...` 一起跑。
真实套件会调用付费模型，**不进 PR 的必过门禁**，由 nightly workflow 承担：

- `.github/workflows/evals.yml` 每天 04:10 UTC（紧跟 Fuzz 03:20 之后）跑
  `./icode eval --output eval-results/run.json --trend evals/trend.json`；**只定时/手动触发，不进 PR 门禁**。
- 每次 trend 运行自动生成 `evals/report-<version>.md`：当前分类通过率、总体趋势、逐用例结果。
  只有 suite SHA、provider/model 和总用例数都相同的旧点才可作为基线；总体或任一分类下降
  **超过 5 个百分点**时标红并让 nightly 失败（恰好 5 个百分点不标红）。
- 仓库配好 `DEEPSEEK_API_KEY` secret 才会真正评测；没配则跳过并打 notice（绿灯，
  因为"缺 secret 的红"只会训练人忽略红灯）。配置一次即恢复。
- 每晚一个趋势点追加进 `evals/trend.json`，版本报告也由 evals-bot 提交回分支
  （`[skip ci]` 避免连带触发全量 CI）。**红跑也提交**——历史必须包含失败。
- 趋势文件上限 90 个点（约一个季度的 nightly），超出自动裁掉最老的；
  文件损坏时命令报错退出，绝不静默重建历史。
- 评测结果、趋势文件与 `report-*.md` 同时上传 artifact `eval-results`，供不翻提交历史的人查。

## trend.json 字段

数组，每元素一次运行：`date`（RFC3339 UTC）、`commit`、`version`、
`provider`/`model`/`suite_sha256`（解释"这次为什么不一样"）、
`total`/`passed`/`failed`/`errors`/`pass_rate`、`duration_ms`，以及
`categories`（各能力维度的同组计数与通过率）。旧趋势点没有 categories 字段仍可读取，
但分类回归会明确显示“无可比基线”，不会伪造历史。
两个相邻点 `pass_rate` 跳变时，先比对 commit 和 suite_sha256：
代码变了还是套件变了，答案在这两个字段里。
