import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import type { WorkflowAuthView } from '../api/workflowPrompts'
import {
  AUTH_MAX_DEFAULT,
  authDirty,
  authLength,
  authRevisionSummary,
  authSaveLabel,
  authSourceLine,
  authTarget,
  normalizeAuthText,
} from './sessionAuth'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'sessionAuth.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}

const DEFAULT_RULES = '读与分析直接做；部署先问。'

function authView(patch: Partial<WorkflowAuthView> = {}): WorkflowAuthView {
  return {
    custom: false,
    rules: '',
    level: '',
    rev: 0,
    max: 240,
    line_max: 300,
    base: { id: 1, name: '标准授权', level: 'L1', rules: DEFAULT_RULES, is_default: true, selected_id: 0 },
    effective: { name: '标准授权', level: 'L1', rules: DEFAULT_RULES, line: `auth: 标准授权 [L1] ${DEFAULT_RULES}`, cut: false },
    revisions: [],
    ...patch,
  }
}

describe('字数上限与服务端一致', () => {
  it('AUTH_MAX_DEFAULT 等于 Go 端 model.AuthProfileRulesMax', () => {
    const go = readFileSync(join(srcDir(), '..', '..', 'internal', 'model', 'workflow_mode.go'), 'utf8')
    const m = go.match(/AuthProfileRulesMax\s*=\s*(\d+)/)
    assert.ok(m, '没找到 AuthProfileRulesMax')
    assert.equal(AUTH_MAX_DEFAULT, Number(m![1]))
  })
})

// 与 internal/store/workflow_auth_custom_test.go 的 TestNormalizeAuthCustom 同一组向量：两边的整理必须逐字一致，
// 否则「保存按钮亮不亮 / 字数」与服务端的判断会对不上。
describe('normalizeAuthText 与服务端的整理一致', () => {
  const cases: Array<[string, string, string]> = [
    ['空串', '', ''],
    ['全空白（含全角空格）', ' \n\t　', ''],
    ['去首尾空白', '  读与分析直接做  ', '读与分析直接做'],
    ['换行与制表符折成单个空格', '读与分析直接做\r\n部署先问\n\n\t推送先问', '读与分析直接做 部署先问 推送先问'],
    ['多个空格与全角空格折成一个', 'a   b　　c', 'a b c'],
    ['去掉控制字符', 'a\x00b\x07c', 'abc'],
    ['C1 控制字符也去掉', 'a\u0085b\u009fc', 'abc'],
    ['C0 的最后一个（U+001F）与 DEL（U+007F）也去掉，而且不当作空白', 'a\x1fb\x7fc', 'abc'],
    ['C0 之后的第一个是空格（U+0020），算空白', 'a\x20b', 'a b'],
    ['C1 的边界：U+0080 去掉、U+00A0 是空白', 'a\u0080b\u00a0c', 'ab c'],
    ['不间断空格也是空白（Go 的 unicode.IsSpace）', 'a\u00a0b', 'a b'],
    ['U+FEFF 不是空白（与 Go 一致，JS 的 \\s 才认它）', 'a\ufeffb', 'a\ufeffb'],
    ['中文标点不受影响', '读与分析；部署、推送先问。', '读与分析；部署、推送先问。'],
  ]
  for (const [name, input, want] of cases) {
    it(name, () => assert.equal(normalizeAuthText(input), want))
  }

  it('字数按字符计，折叠空白之后再数；尾部空白不算', () => {
    assert.equal(authLength('字'.repeat(240)), 240)
    assert.equal(authLength('字'.repeat(241)), 241)
    assert.equal(authLength('字'.repeat(240) + '\n\n\n  \n'), 240)
    assert.equal(authLength('字 '.repeat(120)), 239)
    assert.equal(authLength('😀'.repeat(3)), 3)
  })
})

// 「默认 + 自定义」（#422）：文本框里先放默认版本的文字；与默认一样 / 清空 = 恢复默认，其余才是自定义。
describe('authTarget：草稿最后存成什么', () => {
  const base = { rules: DEFAULT_RULES, level: 'L1' as const }

  it('原样放着默认版本的文字：恢复默认（规则存空串），不留一份与默认相同的「自定义」', () => {
    assert.deepEqual(authTarget(DEFAULT_RULES, 'L1', base), { rules: '', level: 'L1' })
  })

  it('空白整理之后与默认一样也算（换行、多余空格、首尾空白不改变含义）', () => {
    assert.deepEqual(authTarget(`  ${DEFAULT_RULES}\n\n`, 'L1', base), { rules: '', level: 'L1' })
    assert.deepEqual(authTarget('读与分析直接做；\n部署先问。', 'L1', base), { rules: '读与分析直接做；\n部署先问。', level: 'L1' }, '换行折成空格后是「做； 部署」，与默认不同（默认里没有那个空格）')
  })

  it('清空 = 恢复默认；全是空白也一样', () => {
    assert.deepEqual(authTarget('', 'L1', base), { rules: '', level: 'L1' })
    assert.deepEqual(authTarget(' \n\t　', 'L0', base), { rules: '', level: 'L1' }, '恢复默认时等级回到默认版本的')
  })

  it('改过一个字就是自定义，规则原样（未整理）交给服务端，等级用传入的', () => {
    assert.deepEqual(authTarget('只做文档。', 'L1', base), { rules: '只做文档。', level: 'L1' })
    assert.deepEqual(authTarget('只做文档。', 'L0', base), { rules: '只做文档。', level: 'L0' })
  })

  it('文字与默认一样但等级不同（载入了一版历史）：是自定义，不是恢复默认', () => {
    assert.deepEqual(authTarget(DEFAULT_RULES, 'L0', base), { rules: DEFAULT_RULES, level: 'L0' })
  })

  it('默认版本本身是 L0 时，沿用 L0', () => {
    assert.deepEqual(authTarget('', 'L0', { rules: '写入先问', level: 'L0' }), { rules: '', level: 'L0' })
    assert.deepEqual(authTarget('写入先问', 'L0', { rules: '写入先问', level: 'L0' }), { rules: '', level: 'L0' })
  })
})

describe('弹窗里的来源一行与按钮', () => {
  it('来源一行：默认档位 / 你为它选的档位 / 自定义', () => {
    assert.equal(authSourceLine(authView()), '默认版本 · 默认档位「标准授权」L1')
    const picked = authView({ base: { id: 2, name: '谨慎', level: 'L0', rules: '写入先问', is_default: false, selected_id: 2 } })
    assert.equal(authSourceLine(picked), '默认版本 · 你为它选的档位「谨慎」L0')
    const custom = authView({ custom: true, rules: '只做文档', level: 'L0', rev: 3 })
    assert.equal(authSourceLine(custom), '已自定义 v3（L0）· 默认版本是档位「标准授权」')
    // 旧数据里自定义的等级可能是空串：回执按 L1 处理，这里也写 L1，不能留下一对空括号
    assert.equal(authSourceLine(authView({ custom: true, rules: '只做文档', level: '', rev: 1 })), '已自定义 v1（L1）· 默认版本是档位「标准授权」')
    assert.equal(authSourceLine(null), '读取中…')
    assert.equal(authSourceLine(undefined), '读取中…')
  })

  it('来源一行里没有「基于」「覆盖」之类容易误解的话，也不再提 L0 / L1 的选择', () => {
    for (const v of [authView(), authView({ custom: true, rules: 'x', level: 'L1', rev: 1 })]) {
      assert.ok(!/选一档|留空|切换/.test(authSourceLine(v)))
    }
  })

  it('保存按钮的字：有自定义、而草稿最后要存成恢复默认时写「恢复默认」', () => {
    const custom = authView({ custom: true, rules: '只做文档', level: 'L1', rev: 1 })
    assert.equal(authSaveLabel('', 'L1', custom), '恢复默认')
    assert.equal(authSaveLabel('  \n', 'L1', custom), '恢复默认')
    assert.equal(authSaveLabel(DEFAULT_RULES, 'L1', custom), '恢复默认', '把文本框改回默认版本的文字，也是恢复默认')
    assert.equal(authSaveLabel('只做文档与分析', 'L1', custom), '保存')
    // 没有自定义时没有「恢复」可言
    assert.equal(authSaveLabel('', 'L1', authView()), '保存')
    assert.equal(authSaveLabel(DEFAULT_RULES, 'L1', authView()), '保存')
    assert.equal(authSaveLabel('x', 'L1', null), '保存')
  })

  it('有没有改动：没有自定义时原样放着默认文字不算改动；改了才算', () => {
    const none = authView()
    assert.equal(authDirty(DEFAULT_RULES, 'L1', none), false, '文本框原样放着默认版本：没改动')
    assert.equal(authDirty('', 'L1', none), false, '清空等于默认：现在本来就是默认，没改动')
    assert.equal(authDirty(`  ${DEFAULT_RULES}\n`, 'L1', none), false, '空白整理之后一样不算改动')
    assert.equal(authDirty('只做文档', 'L1', none), true)
    assert.equal(authDirty(DEFAULT_RULES, 'L0', none), true, '文字没变但等级不同（载入了历史版本）是新的自定义')
  })

  it('有没有改动：已有自定义时，规则或等级任何一个不同才算；改回默认 / 清空算改动（要恢复默认）', () => {
    const custom = authView({ custom: true, rules: '只做文档', level: 'L0', rev: 1 })
    assert.equal(authDirty('只做文档', 'L0', custom), false)
    assert.equal(authDirty(' 只做文档\n', 'L0', custom), false, '空白整理之后一样就不算改动')
    assert.equal(authDirty('只做文档', 'L1', custom), true, '只改等级也算（载入历史版本时会带上等级）')
    assert.equal(authDirty('只做文档与分析', 'L0', custom), true)
    assert.equal(authDirty('', 'L0', custom), true, '清空 = 想恢复默认')
    assert.equal(authDirty(DEFAULT_RULES, 'L1', custom), true, '改回默认版本的文字 = 想恢复默认')
    assert.equal(authDirty('x', 'L1', null), false)
    assert.equal(authDirty('x', 'L1', undefined), false)
  })

  it('旧数据里自定义的等级是空串：按 L1 比较，不会一打开就显示「有改动」', () => {
    const noLevel = authView({ custom: true, rules: '只做文档', level: '', rev: 1 })
    assert.equal(authDirty('只做文档', 'L1', noLevel), false)
    assert.equal(authDirty('只做文档', 'L0', noLevel), true)
  })

  it('历史摘要：只显示开头；空规则写成「恢复默认」', () => {
    assert.equal(authRevisionSummary('读与分析\n直接做'), '读与分析 直接做')
    assert.equal(authRevisionSummary(''), '（恢复默认：回到档位）')
    assert.equal(authRevisionSummary('字'.repeat(100), 10), `${'字'.repeat(10)}…`)
    // 边界：恰好等于上限不加省略号，多一个字才加（默认上限 60）
    assert.equal(authRevisionSummary('字'.repeat(10), 10), '字'.repeat(10))
    assert.equal(authRevisionSummary('字'.repeat(11), 10), `${'字'.repeat(10)}…`)
    assert.equal(authRevisionSummary('字'.repeat(60)), '字'.repeat(60))
    assert.equal(authRevisionSummary('字'.repeat(61)), `${'字'.repeat(60)}…`)
  })
})

// 面板的结构：钉住「#422 删掉的东西真的没了、留下的东西接对了线」，防止以后有人把档位列表 / 等级切换 / 状态条又加回去。
describe('AuthRulesPanel 的结构（#422）', () => {
  const SRC = readFileSync(join(srcDir(), 'components/feedback/AuthRulesPanel.vue'), 'utf8')
  const tpl = SRC.slice(SRC.indexOf('\n<template>'))

  it('删掉了：档位列表、L0 / L1 切换、状态条、介绍段落', () => {
    for (const gone of ['auth-profile-list', 'auth-profile-option', 'auth-level-', 'auth-status', 'role="radiogroup"']) {
      assert.ok(!tpl.includes(gone), `不该再有 ${gone}`)
    }
    // 「默认版本取自」下拉（只有换档，没有档位列表）在 #422 改进里回到这个页签（异步气泡里不再有授权内容，用户 #21951），所以 asyncStore / selectProfile 又用上了；
    // 它的结构检查在 sessionRulesSettings.test.ts
    assert.ok(!/AUTH_LEVELS|setLevel|authStatusLine|authIsLive/.test(SRC), '脚本里也不该再有这些')
    assert.ok(!tpl.includes('不必先问就能做什么'), '介绍段落删了')
  })

  it('留下并接对线：文本框放默认版本、保存走 authTarget、字数上限只管自定义', () => {
    assert.match(SRC, /draft\.value = a\.custom \? a\.rules : a\.base\.rules/)
    assert.match(SRC, /authTarget\(draft\.value, level\.value, a\.base\)/)
    assert.match(SRC, /store\.saveAuth\(props\.workflowId, t\.rules, t\.level\)/)
    assert.match(SRC, /const overLimit = computed\(\(\) => target\.value\.rules !== '' && count\.value > max\.value\)/)
    assert.match(SRC, /workflowPromptsApi\.previewAuth\(props\.workflowId, target\.value\.rules, target\.value\.level\)/)
    for (const kept of ['auth-text', 'auth-count', 'auth-preview-toggle', 'auth-revisions-toggle', 'auth-save', 'auth-reset', 'auth-cancel', 'auth-source', 'auth-profile-manage']) {
      assert.ok(tpl.includes(`data-testid="${kept}"`), `留着 ${kept}`)
    }
  })

  it('「恢复默认」按钮只在草稿还是自定义时出现（草稿已是默认时保存按钮自己就写「恢复默认」，不重复）', () => {
    assert.match(tpl, /v-if="auth\.custom && target\.rules !== ''"\s+type="button"\s+data-testid="auth-reset"/)
  })

  it('异步没开启的提示只看开关（#421），不看 hook 在不在线', () => {
    assert.match(SRC, /const switchOn = computed\(\(\) => asyncSwitchOn\(asyncView\.value\)\)/)
    assert.match(tpl, /<p v-if="!switchOn"[^>]*data-testid="auth-not-live"/)
  })
})
