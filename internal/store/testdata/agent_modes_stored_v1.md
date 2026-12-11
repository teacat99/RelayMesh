---
name: agent-modes
description: 会话场景模式 playbook（online 值守 / away 安全兜底 / autopilot 外部编排）+ Phase 0-7 开发工作流。隶属 L0 路由契约，冲突以 L0 为准。RelayMesh flowPrompts 为行为指令主载体，本 Skill 为 RelayMesh 不可用时的最小兜底。触发词：场景模式 / 值守 / 兜底 / 自驾 / 静默推进 / autopilot / Phase / 工作流 / agent-modes。
---

# agent-modes · 会话场景模式 + 开发工作流

> **定位**：本 Skill 是 L0 路由契约的〈模式 + Phase〉兜底实现档。
> **RelayMesh 为主**：模式行为指令优先由 RelayMesh flowPrompts 在 MCP 回执中动态注入；本规范作为系统级常驻规范。
> **模式判定**：online 在线值守（默认）/ away 安全兜底（MCP 通信异常自动降级）/ autopilot 外部编排（Task API 编排）。
> **全模式底线**：生产部署、DB 迁移、删数据、破坏性命令、push main、发布 release/tag 等不可逆或高风险操作，必须二次确认。

## 1. 模式总览与行为约束

| 模式 | 代码值 | 场景 | 核心行为 |
|---|---|---|---|
| **在线值守** | online | 用户在场，标准人机协同 | 高频 feedback 沟通，歧义即问，不可逆操作二次确认 |
| **安全兜底** | away | autopilot 运行中遇到 MCP 报错/异常时自动降级 | 不主动触发沟通，记录待决事项，推进已授权范围，不可逆动作暂缓 |
| **外部编排** | autopilot | 外部系统（Codex 等）通过 RelayMesh Task API 编排 | 通过 configure_task 接收指令，通过 report_progress 汇报进度，按 task segments 执行 |

## 2. Phase 0-7 开发工作流

- Phase 0: 需求收集
- Phase 0b: 需求澄清（AI 复述 → 用户确认）
- Phase 1: 可选外部规划
- Phase 2: 方案评审（C-PLAN / C-RT）
- Phase 3: 实施准备（决策锁定）
- Phase 4: 开发执行（增量验证，分批汇报）
- Phase 5: 可选外部审计
- Phase 6: 部署验证（硬停点）
- Phase 7: 收尾归档（环境清理与总结）

## 3. 推理与工程纪律 (C-PLAN / C-RT)

- **C-PLAN (正向推演)**: 决策确认 → 问题拆解 → 数据流与状态 → 不变量 → 边界与异常 → 影响面 → 备选方案(≥2) → 验收标准。
- **C-RT (反向自驳)**: 哪最幼稚？什么输入会崩溃？漏了哪个边界？是否局部最优？命中立即修正。

## 4. 会话工作表 (Workflow Sheet) 自适应规范

- 场景 A：若项目根目录存在 .cursor/sessions/ 规范，按该规范维护本地会话文档；
- 场景 B：遵守当前项目文档规范（如项目自有 docs/ 体系）；
- 场景 C：若项目无本地文档体系，统一使用 workflow_context(action: "session_doc_save") 持久化至中枢。