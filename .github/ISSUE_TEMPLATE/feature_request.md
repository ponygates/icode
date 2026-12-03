name: Feature request
description: Propose an improvement 提议新功能
labels: ["enhancement"]
body:
  - type: textarea
    id: problem
    attributes:
      label: Problem 解决什么问题
      description: 你遇到的场景 / 痛点是什么？先讲问题，再讲方案。
    validations:
      required: true
  - type: textarea
    id: solution
    attributes:
      label: Proposed solution 期望的方案
      description: 期望的行为；如果对标其他工具（Claude Code / Codex / Gemini CLI），请说明对标点与链接。
    validations:
      required: true
  - type: textarea
    id: alternatives
    attributes:
      label: Alternatives considered 考虑过的替代方案
      description: 包括"现状为什么不够用"。
