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
```

用例失败或出错时命令以非零状态退出——绿色的退出码配一堆红用例，是评测套件变成装饰品的开始。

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

校验是严格的：未知字段、重复 id、空 prompt、缺 verify、fixture 路径越界，都会在**任何模型调用之前**报错。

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
真实套件会调用付费模型，只适合手动或定时任务触发，不要放进 PR 的必过门禁。
