# Contributing 贡献指南

感谢参与 iCode！本项目是一个 Go 编写的多模型 AI 编码助手，配套 TUI、桌面（Wails + React）与 VS Code 扩展。

## 开发环境

- Go 1.26+
- Node.js 20+（桌面 / TUI 前端部分）
- Windows / macOS / Linux 均可开发；CI 三平台验证

## 提交前必做

```bash
# 1. 静态检查（CI 门禁同款）
golangci-lint run ./...

# 2. 全量测试
go test ./...

# 3. 文档一致性门禁（README 徽章 / CHANGELOG / version.go 三处版本一致）
bash scripts/check_docs.sh
```

涉及 `desktop/` 时：

```bash
cd desktop && npm run build   # tsc 全量类型检查
npm test                      # vitest
```

## 提交规范

- 一个 PR 只做一件事：修 bug 或加功能，不混排重构
- Commit message 用英文祈使句（`Fix session busy race in engine.Send`）
- 新增功能需带测试；修 bug 需先写复现测试再修
- 面向用户的变更需更新 `CHANGELOG.md`（对齐 `version.go` 版本）

## 代码约定

- 系统提示词、引擎注释中的关键决策请写清"为什么"（现有注释风格：决策+背景+回归风险）
- 会话 / 工具路径的改动必须考虑 `-race`（CI 强制）
- 安全相关（权限围栏、签名、API 鉴权、提示注入围栏）改动请在 PR 描述中显式标注，便于重点评审

## 版本与发布

- 版本号唯一真相源：`version.go`
- 发布由 CI 完成（tag → build.yml release job），产物 minisign 签名
- 详见 `.github/workflows/build.yml`

## 报告问题

- Bug / 功能建议：GitHub Issues（先用现有 issue 搜索避免重复）
- 安全漏洞：勿开公开 issue，见 [SECURITY.md](SECURITY.md)
