name: Bug report
description: Something is broken 报告缺陷
labels: ["bug"]
body:
  - type: markdown
    attributes:
      value: |
        提交前请先搜索已有 issue，避免重复。安全漏洞请走 [SECURITY.md](../blob/main/SECURITY.md)，勿用此模板。
  - type: textarea
    id: what-happened
    attributes:
      label: What happened 发生了什么
      description: 简述现象与期望行为的差异
    validations:
      required: true
  - type: textarea
    id: repro
    attributes:
      label: Reproduction 复现步骤
      placeholder: |
        1. icode chat 进入会话
        2. 输入 "..."
        3. 观察到 ...
    validations:
      required: true
  - type: textarea
    id: logs
    attributes:
      label: Logs / screenshots 日志或截图
      description: TUI 报错、`~/.icode/` 下的日志片段、桌面控制台输出等。注意先删掉 API key 等敏感信息。
  - type: input
    id: version
    attributes:
      label: iCode version 版本
      description: "`icode --version` 或 CHANGELOG 中的版本号"
    validations:
      required: true
  - type: dropdown
    id: surface
    attributes:
      label: Surface 使用端
      options:
        - CLI / TUI
        - Desktop 桌面
        - VS Code 扩展
        - ACP（Zed 等编辑器）
        - 自动化 / scheduler
        - 其他
    validations:
      required: true
  - type: input
    id: os
    attributes:
      label: OS + provider 操作系统与模型供应商
      placeholder: "Windows 11 / openrouter:free"
