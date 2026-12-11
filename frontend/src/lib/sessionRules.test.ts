import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { AsyncModeView, AuthProfile } from '../api/types'
import type { WorkflowPromptsView } from '../api/workflowPrompts'
import {
  RULES_ENTRY_TITLE,
  rulesAuthLine,
  rulesEntryDotState,
  rulesEntryStateLabel,
  rulesEntryTitle,
  rulesResidentLine,
} from './sessionRules'

function profile(patch: Partial<AuthProfile> = {}): AuthProfile {
  return {
    id: 1,
    name: '标准授权',
    level: 'L1',
    rules: '读与分析直接做；部署先问。',
    is_default: true,
    sort: 0,
    created_at: '2026-12-09T00:00:00Z',
    updated_at: '2026-12-09T00:00:00Z',
    ...patch,
  }
}

function asyncView(patch: Partial<AsyncModeView> = {}): AsyncModeView {
  return {
    workflow_id: 'wf',
    enabled: true,
    ever_enabled: true,
    effective: true,
    mode: 'async',
    can_enable: true,
    hook_fresh_minutes: 60,
    profile_id: 0,
    profile: profile(),
    ...patch,
  }
}

function prompts(patch: Partial<WorkflowPromptsView> = {}): WorkflowPromptsView {
  return {
    workflow_id: 'wf',
    resident: '',
    resident_rev: 0,
    told: true,
    told_rev: 0,
    max: 1200,
    revisions: [],
    ...patch,
  }
}

describe('会话规范入口的文字（#422）', () => {
  it('标题固定是「会话规范」', () => {
    assert.equal(RULES_ENTRY_TITLE, '会话规范')
  })

  it('授权那一行：开关开着写当前规则的名字与等级；自定义的名字服务端已带「·自定义」，再补一句默认版本是哪一档', () => {
    assert.equal(rulesAuthLine(asyncView()), '授权：标准授权 · L1 可回滚的改动直接做')
    const custom = asyncView({
      auth_custom: true,
      profile: profile({ name: '标准授权·自定义', level: 'L0', rules: '只做文档' }),
      base_profile: profile(),
    })
    assert.equal(rulesAuthLine(custom), '授权：标准授权·自定义 · L0 只读，写入先问（这个会话自定义的，默认版本是档位「标准授权」）')
  })

  it('授权那一行按开关判断（#421）：开着但 hook 离线（effective=false）也照常写规则，不改口成「没生效」', () => {
    const stale = asyncView({ effective: false, mode: 'sync', reason: 'hook_stale', reason_text: 'hook 太久没出现' })
    assert.equal(rulesAuthLine(stale), '授权：标准授权 · L1 可回滚的改动直接做')
    const noHook = asyncView({ effective: false, mode: 'sync', reason: 'no_hook' })
    assert.equal(rulesAuthLine(noHook), '授权：标准授权 · L1 可回滚的改动直接做')
  })

  it('开关关着：写明还没开启、现在也可以先设；加载中 / 没有状态同理', () => {
    const off = asyncView({ enabled: false, ever_enabled: false, effective: false, mode: 'sync', reason: 'disabled' })
    assert.match(rulesAuthLine(off), /^授权：异步对话没有开启，开启后规则才写进回执的 auth: 行（现在也可以先设好）$/)
    assert.match(rulesAuthLine(null), /异步对话没有开启/)
    assert.match(rulesAuthLine(undefined), /异步对话没有开启/)
  })

  it('开关开着但还没有档位信息（读取中）：写「读取中…」', () => {
    assert.equal(rulesAuthLine(asyncView({ profile: undefined })), '授权：读取中…')
  })

  it('老服务端没有 auth_custom / base_profile：按「没有自定义」处理，不报错', () => {
    const old = asyncView()
    assert.equal(old.auth_custom, undefined)
    assert.equal(rulesAuthLine(old), '授权：标准授权 · L1 可回滚的改动直接做')
  })

  it('常驻那一行：未设置 / 待读 / 已读到', () => {
    assert.equal(rulesResidentLine(null), '常驻：未设置')
    assert.equal(rulesResidentLine(prompts()), '常驻：未设置')
    assert.equal(rulesResidentLine(prompts({ resident: '先做完任务', resident_rev: 2, told: false })), '常驻：v2 · 智能体还没读到，下一次回执会带给它')
    assert.equal(rulesResidentLine(prompts({ resident: '先做完任务', resident_rev: 2, told: true })), '常驻：v2 · 智能体已读到，之后每次回执都带')
    // 清空过的常驻规则（rev>0 但文字为空）当未设置；智能体还没收到「已清除」的说明时多一句交代
    assert.equal(rulesResidentLine(prompts({ resident: '  ', resident_rev: 3, told: true })), '常驻：未设置')
    assert.equal(
      rulesResidentLine(prompts({ resident: '', resident_rev: 3, told: false })),
      '常驻：已清除（v3），智能体下一次回执会收到「已清除」的说明',
    )
    assert.equal(rulesEntryDotState(prompts({ resident: '', resident_rev: 3, told: false })), 'unset', '清空后圆点不亮')
  })

  it('悬停说明三行：入口是什么 + 授权现状 + 常驻现状', () => {
    const lines = rulesEntryTitle(asyncView(), prompts({ resident: '先做完任务', resident_rev: 2, told: true })).split('\n')
    assert.equal(lines.length, 3)
    assert.match(lines[0], /^会话规范：.*授权规则、常驻规则与唤醒词.*点开查看与修改。$/)
    assert.equal(lines[1], '授权：标准授权 · L1 可回滚的改动直接做')
    assert.equal(lines[2], '常驻：v2 · 智能体已读到，之后每次回执都带')
  })

  it('小圆点只反映常驻规则：待读才亮黄点', () => {
    assert.equal(rulesEntryDotState(null), 'unset')
    assert.equal(rulesEntryDotState(prompts()), 'unset')
    assert.equal(rulesEntryDotState(prompts({ resident: 'x', resident_rev: 1, told: false })), 'unread')
    assert.equal(rulesEntryDotState(prompts({ resident: 'x', resident_rev: 1, told: true })), 'read')
  })

  it('手机菜单条目右侧：常驻规则的读取状态（前面写明是常驻，免得和「会话规范」混起来）', () => {
    assert.equal(rulesEntryStateLabel(null), '常驻 未设置')
    assert.equal(rulesEntryStateLabel(prompts({ resident: 'x', resident_rev: 4, told: false })), '常驻 v4 · 待读')
    assert.equal(rulesEntryStateLabel(prompts({ resident: 'x', resident_rev: 4, told: true })), '常驻 v4 · 已读')
  })
})
