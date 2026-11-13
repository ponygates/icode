# 基准回归门禁（bench guard）

> 审查问题（质量与安全 #6）：性能优化无基准回归保护——v0.4.x 的渲染/
> token 优化只有手工 probe，下一次改动悄悄翻倍耗时也没人知道。

## 被守卫的热路径

| 基准 | 包 | 为什么值得守 |
|---|---|---|
| `BenchmarkRenderMarkdown` / `…Narrow` | `internal/tui` | 流式回复每帧渲染的必经路径（v0.4.2 表格/CJK/换行优化对象） |
| `BenchmarkBudgetEnforcerEnforce` | `internal/llm/tokenopt` | 每个工具输出进 messageLog 前的裁剪 |
| `BenchmarkCacheAwareCompactorPlan` | `internal/llm/tokenopt` | 每轮 auto-compact 的会话累积大小计算 |
| `BenchmarkAppendSSEData` / `…Overflow` | `internal/mcp` | 每条 MCP SSE data 行执行；超限拒绝路径（防内存炸弹）本身也要便宜 |

## 使用

```bash
# 1) 跑基准（同一台机器上对比才有意义）
go test ./internal/llm/tokenopt/ ./internal/mcp/ ./internal/tui/ \
    -run xxx -bench . -benchtime 1s -count 6 > new.txt

# 2) 首次：把 new.txt 存为这台机器的 baseline
cp new.txt benchmarks/baseline_$(uname -s).txt   # 本机生成后提交进仓库

# 3) 之后：对比（中位数 ns/op，回归 >30% 即 FAIL）
scripts/bench_guard.sh new.txt benchmarks/baseline_$(uname -s).txt
```

> ⚠️ **Windows / PowerShell 5.1 坑**：`>` 重定向默认写 UTF-16LE（带
> `FF FE` BOM），门禁的 awk 读不出来（表现是 "no common benchmarks"）。
> 在 Git Bash 里跑上面整段命令即可（`baseline_Windows.txt` 就是这么
> 生成的）；必须用 PowerShell 时改用：
> `go test ... | Out-File -Encoding utf8 new.txt`，再用
> `bash -c "tr -d '\r' < new.txt > new_lf.txt"` 去掉 CR。

## 规则

- **只比同一台机器的比值**——绝对耗时跨机器无意义，baseline 按机器类
  分文件提交（`baseline_Windows.txt` / `baseline_Linux.txt`）。
- **中位数而非均值**：共享 runner / 笔记本都有多秒级的调度毛刺，
  `-count 6` + 中位数吃掉一两个坏样本。
- **阈值 30%**（`BENCH_REGRESSION_MAX` 可覆盖）：CI 共享 runner 噪声
  常态 ±20%，更紧会"因天气失败"而不是因代码失败。
- **回归失败的处理**：修掉它；确属合理（换了更贵但必要的实现）则重录
  baseline 并在提交信息里写明理由——重录不是逃生舱，是留痕的决策。
- 新增基准会提示"refresh baseline"——首次对比前先录入。

## baseline 文件

`baseline_*.txt` 是 `go test -bench` 的原样输出，包含环境行
（`goos:`/`goarch:`/`pkg:`/`cpu:`），便于事后核对当时的环境。
