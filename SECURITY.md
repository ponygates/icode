# Security Policy 安全策略

## Supported Versions 支持版本

| Version | Supported |
| ------- | --------- |
| latest release (see [CHANGELOG](CHANGELOG.md)) | ✅ |
| older releases | ❌ |

iCode 迭代较快，仅修复最新发布版本中的安全问题。

## Reporting a Vulnerability 漏洞报告

**请勿通过公开 issue 报告安全漏洞。**

Please report vulnerabilities privately via [GitHub Security Advisories](https://github.com/ponygates/icode/security/advisories/new).

提交时请尽量包含：

- 问题类型（如命令注入、路径穿越、提示注入、签名绕过）
- 复现步骤 / PoC
- 影响版本与平台
- 您对修复的建议（可选）

我们会在 **7 天内**确认收到，并在确认后尽快修复。修复发布后会在 CHANGELOG 与安全公告中致谢报告者（除非您希望匿名）。

## Scope 安全范围

以下属于我们的安全边界：

- **工具执行沙箱**：bash / 文件工具的权限围栏（permission gate）与拒绝路径
- **签名与更新链**：minisign 签名验证、自动更新完整性
- **API 暴露面**：本地 server 的鉴权（apiToken / loopback 信任边界）
- **提示注入防御**：`<untrusted_content>` 围栏与工具输出隔离
- **凭据处理**：provider key / minisign 私钥的存储与传输路径

以下通常**不在**范围内（但欢迎讨论）：

- 用户主动把密钥写进仓库或会话记录造成的信息泄露
- 对第三方 provider / 上游模型的依赖问题
- 社会工程类问题

## Signing 签制

正式发布产物使用 [minisign](https://jedisct1.github.io/minisign/) 签名，
公钥随源码分发（`scripts/signing/icode.pub`，并内置二进制）。
私钥仅存在于发布 CI 的 secret 中，永不入库。
