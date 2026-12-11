package store

import (
	"context"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 内置规范的「出厂旧文」登记与升级（#386）。
//
// 内置的 agent-modes 规范只在库里没有它时播种一次（SeedBuiltinNorms），之后改了出厂文案，存量库不会跟着变——
// 异步对话的回执 active_skills: 行就一直写着「online 值守 / away 安全兜底 / autopilot 外部编排」，
// 而这三种模式在异步里没有对应物。所以启动时把「逐字还是出厂旧文」的字段刷新成当前出厂文案：
// 摘要（summary）与正文（content）各自判断，用户改过的字段原样保留，改过哪个就只留哪个。
//
// 旧文不止上一版：2026-09-07（提交 5d47e1cd）播种的是最早的一版，2026-10-09 的 3e5a49fb 改过「RelayMesh 为主」那一句，
// 但存量库不会跟着变——实际读过的那台线上库存着的就是最早的一版，只认上一版会让它永远升不上来，所以两版都登记。
// 摘要两版相同，只登记一份。
// 前提（有测试守着）：旧文互不相同，也都不等于当前出厂文案——否则「刷新」会在每次启动时重复发生。

// agentModesSummaryPre386 是 #386 之前的内置摘要（两版正文共用）。
const agentModesSummaryPre386 = "会话场景模式 playbook（online 值守 / away 安全兜底 / autopilot 外部编排）+ Phase 0-7 开发工作流。"

// agentModesContentV1 是最早的一版内置正文（提交 5d47e1cd，2026-09-07）。实际读过的那台线上库存着的就是它
// （testdata/agent_modes_stored_v1.md 是用 manage_skills 的 get 从那台库里读出来的原文，测试核对它与这里逐字相同）。
const agentModesContentV1 = `---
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
- 场景 C：若项目无本地文档体系，统一使用 workflow_context(action: "session_doc_save") 持久化至中枢。`

// agentModesContentPre386 是 #386 之前的内置正文（提交 3e5a49fb，2026-10-09：删掉「我的状态」之后改了「RelayMesh 为主」那句）。
const agentModesContentPre386 = `---
name: agent-modes
description: 会话场景模式 playbook（online 值守 / away 安全兜底 / autopilot 外部编排）+ Phase 0-7 开发工作流。隶属 L0 路由契约，冲突以 L0 为准。RelayMesh flowPrompts 为行为指令主载体，本 Skill 为 RelayMesh 不可用时的最小兜底。触发词：场景模式 / 值守 / 兜底 / 自驾 / 静默推进 / autopilot / Phase / 工作流 / agent-modes。
---

# agent-modes · 会话场景模式 + 开发工作流

> **定位**：本 Skill 是 L0 路由契约的〈模式 + Phase〉兜底实现档。
> **RelayMesh 为主**：在线值守的等待 / 超时指令由 RelayMesh flowPrompts 在 MCP 回执中动态注入；away / autopilot 是智能体按场景自行进入的行为约定（Hub 里没有「我的状态」开关，也不再注入对应回执），以本规范为准。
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
- 场景 C：若项目无本地文档体系，统一使用 workflow_context(action: "session_doc_save") 持久化至中枢。`

// builtinNormUpgrade 登记一条内置规范：当前出厂文案，以及它出厂时写过的旧摘要、旧正文。
type builtinNormUpgrade struct {
	name            string
	summary         string
	content         string
	legacySummaries []string
	legacyContents  []string
}

var builtinNormUpgrades = []builtinNormUpgrade{{
	name:            "agent-modes",
	summary:         DefaultAgentModesSummary,
	content:         DefaultAgentModesContent,
	legacySummaries: []string{agentModesSummaryPre386},
	legacyContents:  []string{agentModesContentPre386, agentModesContentV1},
}}

// upgradeBuiltinNorms 把存量库里「还是出厂旧文」的内置规范字段刷新成当前出厂文案，返回改动的字段数；幂等。
// 每个字段用「名称 + 旧文逐字相同」做条件更新（比较并替换）：启动时与用户在网页里保存规范撞上也不会盖掉用户刚存的内容；
// 改了文字的字段、被用户停用的规范、别的规范，一概不碰。更新时间随之刷新，页面上能看出它变过。
func (s *Store) upgradeBuiltinNorms(ctx context.Context) (int64, error) {
	var changed int64
	for _, u := range builtinNormUpgrades {
		for _, f := range []struct {
			column  string
			current string
			legacy  []string
		}{
			{"summary", u.summary, u.legacySummaries},
			{"content", u.content, u.legacyContents},
		} {
			for _, old := range f.legacy {
				res := s.db.WithContext(ctx).Model(&model.UserNorm{}).
					Where("name = ? AND "+f.column+" = ?", u.name, old).
					Updates(map[string]any{f.column: f.current, "updated_at": time.Now()})
				if res.Error != nil {
					return changed, res.Error
				}
				changed += res.RowsAffected
			}
		}
	}
	return changed, nil
}
