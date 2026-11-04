// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { GuiWakeConfig, GuiWakePreview, GuiWakeResult, HostView } from '../../api/terminal'
import {
  GUI_RECENT_MS,
  GUI_UNKNOWN_COOLDOWN_MS,
  TARGET_ID_RE,
  blankTargetDraft,
  classifyRunFailure,
  clearDefaultTarget,
  cooldownUntilAfter,
  draftFromTarget,
  failureView,
  guiHostChoices,
  hasDraftErrors,
  issueText,
  loadLock,
  outcomeView,
  ownTarget,
  previewChanges,
  previewFingerprint,
  probeSummary,
  remainingText,
  removeOwnTarget,
  repoProblem,
  sameDraft,
  savedDraft,
  saveLock,
  sendGate,
  setDefaultTarget,
  shortConv,
  targetSourceLabel,
  textLayerLabel,
  upsertOwnTarget,
  validateTargetDraft,
  type SendGateInput,
} from './guiWake'

const WF = 'wf-web-20261019-abc123'
const CONV = '0a1b2c3d-1111-2222-3333-444455556666'
const HOST_A = 'RM-AAAA-BBBB-CCCC-DDDD'
const HOST_B = 'RM-EEEE-FFFF-GGGG-HHHH'

class MemStorage {
  data = new Map<string, string>()
  getItem(k: string) {
    return this.data.get(k) ?? null
  }
  setItem(k: string, v: string) {
    this.data.set(k, v)
  }
}

const cfg = (over: Partial<GuiWakeConfig> = {}): GuiWakeConfig => ({
  targets: [{ id: 't-1', workflow_id: 'wf-other', host: HOST_B, text_mode: 'template' }],
  ...over,
})

const preview = (over: Partial<GuiWakePreview> = {}): GuiWakePreview => ({
  workflow_id: WF,
  action: 'resume',
  target: { host: HOST_A, host_name: '办公室台式机', online: true, repo: 'repo:github.com/o/r', text_mode: 'template', source: 't-1' },
  conversation_id: CONV,
  text: '请继续这个工作流',
  text_layer: 'builtin',
  text_chars: 8,
  issues: [],
  warnings: [],
  can_run: true,
  ...over,
})

const gateIn = (over: Partial<SendGateInput> = {}): SendGateInput => ({
  preview: preview(),
  loading: false,
  submitting: false,
  dirty: false,
  consent: true,
  lockedUntil: 0,
  now: 1_000_000,
  ...over,
})

const host = (over: Partial<HostView> = {}): HostView =>
  ({ machine_code: HOST_A, remark: '', status: 'enabled', temporary: false, online: true, hostname: 'desk', os: 'windows', arch: 'x64', ...over }) as HostView

describe('目标草稿', () => {
  it('draftFromTarget 去空白、规整文字来源；没有目标是空白草稿', () => {
    assert.deepEqual(draftFromTarget({ host: ` ${HOST_A} `, repo: ' repo:x/y ', text_mode: 'PLAIN' }), { host: HOST_A, repo: 'repo:x/y', textMode: 'plain' })
    assert.deepEqual(draftFromTarget({ host: HOST_A, text_mode: 'weird' }), { host: HOST_A, repo: '', textMode: 'template' })
    assert.deepEqual(draftFromTarget(null), blankTargetDraft())
    assert.deepEqual(draftFromTarget(undefined), blankTargetDraft())
  })

  it('savedDraft：专属目标优先，其次默认目标，都没有就空白', () => {
    const c = cfg({ targets: [{ id: 't-9', workflow_id: WF, host: HOST_A, repo: 'repo:a/b', text_mode: 'plain' }], default: { host: HOST_B } })
    assert.deepEqual(savedDraft(c, WF), { host: HOST_A, repo: 'repo:a/b', textMode: 'plain' })
    assert.deepEqual(savedDraft(c, 'wf-else'), { host: HOST_B, repo: '', textMode: 'template' })
    assert.deepEqual(savedDraft(cfg(), WF), blankTargetDraft())
    assert.deepEqual(savedDraft(null, WF), blankTargetDraft())
    assert.equal(ownTarget(c, `  ${WF} `)?.id, 't-9')
    assert.equal(ownTarget(c, ''), undefined)
  })

  it('sameDraft 忽略首尾空白，其余字段都比', () => {
    const a = { host: HOST_A, repo: 'repo:a/b', textMode: 'template' as const }
    assert.equal(sameDraft(a, { ...a, host: ` ${HOST_A} ` }), true)
    assert.equal(sameDraft(a, { ...a, repo: '' }), false)
    assert.equal(sameDraft(a, { ...a, textMode: 'plain' }), false)
  })
})

describe('校验', () => {
  it('repoProblem：要 repo: 开头、有内容、不含空白与控制字符、不超长', () => {
    assert.equal(repoProblem('repo:github.com/o/r'), '')
    assert.notEqual(repoProblem('github.com/o/r'), '')
    assert.notEqual(repoProblem('repo:'), '')
    assert.notEqual(repoProblem('repo:a b'), '')
    assert.notEqual(repoProblem('repo:a\tb'), '')
    assert.notEqual(repoProblem('repo:a\u200bb'), '') // 零宽字符
    assert.notEqual(repoProblem('repo:' + 'x'.repeat(200)), '') // 超过 200 字节
    assert.equal(repoProblem('repo:' + 'x'.repeat(195)), '')
  })

  it('validateTargetDraft：主机必填，仓库可空但写了就要对', () => {
    assert.equal(validateTargetDraft({ host: '', repo: '', textMode: 'template' }).host !== undefined, true)
    assert.equal(hasDraftErrors(validateTargetDraft({ host: HOST_A, repo: '', textMode: 'template' })), false)
    assert.equal(hasDraftErrors(validateTargetDraft({ host: HOST_A, repo: '  ', textMode: 'template' })), false)
    const bad = validateTargetDraft({ host: HOST_A, repo: 'oops', textMode: 'template' })
    assert.equal(hasDraftErrors(bad), true)
    assert.equal(bad.host, undefined)
    assert.notEqual(bad.repo, undefined)
  })
})

describe('整份配置的读-改-写', () => {
  const draft = { host: HOST_A, repo: ' repo:a/b ', textMode: 'plain' as const }

  it('新增专属目标：生成合法编号，其余条目与默认目标原样保留，不改入参', () => {
    const base = cfg({ default: { host: HOST_B, repo: 'repo:d/d' } })
    const snapshot = JSON.stringify(base)
    const r = upsertOwnTarget(base, WF, draft, 50, taken => (taken.has('t-fixed') ? 't-other' : 't-fixed'))
    assert.equal(r.ok, true)
    if (!r.ok) return
    assert.equal(r.config.targets.length, 2)
    assert.deepEqual(r.config.targets[0], base.targets[0])
    assert.deepEqual(r.config.targets[1], { id: 't-fixed', workflow_id: WF, host: HOST_A, repo: 'repo:a/b', text_mode: 'plain' })
    assert.deepEqual(r.config.default, { host: HOST_B, repo: 'repo:d/d' })
    assert.equal(JSON.stringify(base), snapshot)
  })

  it('默认的编号生成器给出符合服务端写法的编号，并避开已有编号', () => {
    const r = upsertOwnTarget(cfg(), WF, draft, 50)
    assert.equal(r.ok, true)
    if (!r.ok) return
    const id = r.config.targets[1]!.id
    assert.match(id, TARGET_ID_RE)
    assert.notEqual(id, 't-1')
  })

  it('已有专属目标就改它（编号不变）；仓库留空时不写 repo 字段', () => {
    const base = cfg({ targets: [{ id: 't-7', workflow_id: WF, host: HOST_B, repo: 'repo:old/old', text_mode: 'template' }] })
    const r = upsertOwnTarget(base, WF, { host: HOST_A, repo: '', textMode: 'template' }, 1)
    assert.equal(r.ok, true) // 改已有的不占新名额，即使已经到上限
    if (!r.ok) return
    assert.deepEqual(r.config.targets, [{ id: 't-7', workflow_id: WF, host: HOST_A, text_mode: 'template' }])
    assert.equal('repo' in r.config.targets[0]!, false)
  })

  it('专属目标满了：新增被拒绝并说清原因；上限为 0 表示读不到上限，不拦', () => {
    const full = upsertOwnTarget(cfg(), WF, draft, 1)
    assert.equal(full.ok, false)
    if (!full.ok) assert.match(full.reason, /上限/)
    assert.equal(upsertOwnTarget(cfg(), WF, draft, 0).ok, true)
  })

  it('缺少工作流编号被拒绝', () => {
    assert.equal(upsertOwnTarget(cfg(), '  ', draft, 50).ok, false)
  })

  it('removeOwnTarget：只删这个会话的；没有就说明', () => {
    const base = cfg({ targets: [...cfg().targets, { id: 't-2', workflow_id: WF, host: HOST_A }] })
    const r = removeOwnTarget(base, WF)
    assert.equal(r.ok, true)
    if (r.ok) assert.deepEqual(r.config.targets.map(t => t.id), ['t-1'])
    const none = removeOwnTarget(cfg(), WF)
    assert.equal(none.ok, false)
  })

  it('setDefaultTarget / clearDefaultTarget', () => {
    const set = setDefaultTarget(cfg(), draft)
    assert.equal(set.ok, true)
    if (!set.ok) return
    assert.deepEqual(set.config.default, { host: HOST_A, repo: 'repo:a/b', text_mode: 'plain' })
    assert.equal(set.config.targets.length, 1)
    const cleared = clearDefaultTarget(set.config)
    assert.equal(cleared.ok, true)
    if (cleared.ok) assert.equal('default' in cleared.config, false)
    assert.equal(clearDefaultTarget(cfg()).ok, false)
  })

  it('入参是 null / 缺 targets 时也能工作', () => {
    const r = upsertOwnTarget(null, WF, draft, 50, () => 't-x')
    assert.equal(r.ok, true)
    if (r.ok) assert.deepEqual(r.config.targets.map(t => t.id), ['t-x'])
    const r2 = setDefaultTarget({ targets: undefined as unknown as [] }, draft)
    assert.equal(r2.ok, true)
  })
})

describe('主机候选', () => {
  it('只留已启用且装了 Agent 的主机，在线的在前，离线与系统写进文字', () => {
    const list = [
      host({ machine_code: 'RM-OFFL-AAAA-BBBB-CCCC', online: false, remark: '备用机' }),
      host({ machine_code: HOST_A, online: true, remark: '办公室台式机' }),
      host({ machine_code: 'RM-SSHH-AAAA-BBBB-CCCC', kind: 'ssh' }),
      host({ machine_code: 'RM-DISA-AAAA-BBBB-CCCC', status: 'disabled' }),
    ]
    const choices = guiHostChoices(list)
    assert.deepEqual(choices.map(c => c.code), [HOST_A, 'RM-OFFL-AAAA-BBBB-CCCC'])
    assert.equal(choices[0]!.label, '办公室台式机 · windows')
    assert.equal(choices[1]!.label, '备用机 · windows（离线）')
    assert.equal(choices[0]!.online, true)
  })

  it('当前主机不在列表里也保留一项并说明，不让下拉框悄悄变空', () => {
    const choices = guiHostChoices([host()], HOST_B)
    assert.equal(choices.length, 2)
    assert.equal(choices[1]!.code, HOST_B)
    assert.match(choices[1]!.label, /不在可选的主机里/)
    assert.equal(guiHostChoices([host()], HOST_A).length, 1)
    assert.deepEqual(guiHostChoices(null), [])
  })
})

describe('预览', () => {
  it('文字层、目标来源、会话编号的写法', () => {
    assert.equal(textLayerLabel('session', 'template'), '这个会话的「唤醒词」模板')
    assert.equal(textLayerLabel('global', 'template'), '设置里的全局覆盖')
    assert.equal(textLayerLabel('builtin', 'template'), '内置默认模板')
    assert.match(textLayerLabel('builtin', 'plain'), /继续/)
    assert.equal(textLayerLabel('mystery', 'template'), '')
    assert.equal(targetSourceLabel('default'), '默认目标')
    assert.equal(targetSourceLabel('t-1'), '这个会话的专属目标')
    assert.equal(targetSourceLabel(''), '')
    assert.equal(shortConv(CONV), '0a1b2c3d…6666')
    assert.equal(shortConv('abc'), 'abc')
    assert.equal(shortConv(undefined), '')
  })

  it('issueText：no_target 指向网页上的目标设置，其余原样', () => {
    assert.match(issueText({ code: 'no_target', message: '用 PUT /api/v1/terminal/gui-wake/targets 配置' }), /目标设置/)
    assert.equal(issueText({ code: 'host_offline', message: '主机离线' }), '主机离线')
  })

  it('previewChanges：主机、会话、仓库、文字任何一样变了都报出来', () => {
    const a = previewFingerprint(preview())
    assert.deepEqual(previewChanges(a, previewFingerprint(preview())), [])
    assert.deepEqual(previewChanges(a, previewFingerprint(preview({ conversation_id: 'ffffffff-1111-2222-3333-444455556666' }))), ['会话'])
    assert.deepEqual(previewChanges(a, previewFingerprint(preview({ text: '换了一句' }))), ['唤醒词文字'])
    const moved = preview({ target: { host: HOST_B, online: true, repo: 'repo:z/z', text_mode: 'template', source: 'default' } })
    assert.deepEqual(previewChanges(a, previewFingerprint(moved)), ['主机', '仓库分组'])
    assert.deepEqual(previewChanges(null, a), [])
    assert.deepEqual(previewChanges(a, null), ['预览'])
    assert.equal(previewFingerprint(null), null)
  })
})

describe('冷却与本地记忆', () => {
  it('unknown 之后挡 5 分钟，其他结果挡 1 分钟', () => {
    assert.equal(cooldownUntilAfter('unknown', 1000), 1000 + GUI_UNKNOWN_COOLDOWN_MS)
    assert.equal(cooldownUntilAfter('sent', 1000), 1000 + GUI_RECENT_MS)
    assert.equal(cooldownUntilAfter('not_sent', 1000), 1000 + GUI_RECENT_MS)
    assert.equal(GUI_UNKNOWN_COOLDOWN_MS, 300_000)
  })

  it('remainingText', () => {
    assert.equal(remainingText(35_000), '35 秒')
    assert.equal(remainingText(34_001), '35 秒')
    assert.equal(remainingText(252_000), '4 分 12 秒')
    assert.equal(remainingText(240_000), '4 分钟')
    assert.equal(remainingText(-5), '0 秒')
  })

  it('loadLock / saveLock：按工作流分开；没有存储或存了坏值都当没有', () => {
    const s = new MemStorage()
    assert.equal(loadLock(s, WF), 0)
    saveLock(s, WF, 123_456)
    assert.equal(loadLock(s, WF), 123_456)
    assert.equal(loadLock(s, 'wf-else'), 0)
    s.setItem('rm_gui_wake_lock:' + WF, 'not-a-number')
    assert.equal(loadLock(s, WF), 0)
    assert.equal(loadLock(null, WF), 0)
    assert.doesNotThrow(() => saveLock(null, WF, 1))
    const throwing = {
      getItem() {
        throw new Error('blocked')
      },
      setItem() {
        throw new Error('blocked')
      },
    }
    assert.equal(loadLock(throwing, WF), 0)
    assert.doesNotThrow(() => saveLock(throwing, WF, 1))
  })
})

describe('sendGate：按钮能不能点', () => {
  it('全部满足时可点', () => {
    assert.deepEqual(sendGate(gateIn()), { enabled: true, reason: '' })
  })

  it('提交中：灰着，不再提示别的', () => {
    assert.deepEqual(sendGate(gateIn({ submitting: true })), { enabled: false, reason: '' })
  })

  it('目标设置没保存：先保存（预览反映的是已保存的配置）', () => {
    const g = sendGate(gateIn({ dirty: true }))
    assert.equal(g.enabled, false)
    assert.match(g.reason, /还没保存/)
  })

  it('预览还没到或在重读：等一下', () => {
    assert.match(sendGate(gateIn({ preview: null })).reason, /正在读取/)
    assert.match(sendGate(gateIn({ loading: true })).reason, /正在读取/)
  })

  it('服务端说不能发送：报第一个原因（no_target 写成网页上的说法）', () => {
    const g = sendGate(gateIn({ preview: preview({ can_run: false, issues: [{ code: 'host_offline', message: '目标主机离线' }, { code: 'x', message: '别的' }] }) }))
    assert.equal(g.enabled, false)
    assert.match(g.reason, /目标主机离线/)
    assert.doesNotMatch(g.reason, /别的/)
    assert.match(sendGate(gateIn({ preview: preview({ can_run: false, issues: [{ code: 'no_target', message: '用 PUT …' }] }) })).reason, /目标设置/)
    assert.match(sendGate(gateIn({ preview: preview({ can_run: false, issues: [] }) })).reason, /没有给出原因/)
  })

  it('本地冷却中：写明还要多久；到点就放开', () => {
    const g = sendGate(gateIn({ lockedUntil: 1_000_000 + 65_000 }))
    assert.equal(g.enabled, false)
    assert.match(g.reason, /1 分 5 秒/)
    assert.equal(sendGate(gateIn({ lockedUntil: 1_000_000 })).enabled, true)
  })

  it('没勾确认：不能发', () => {
    const g = sendGate(gateIn({ consent: false }))
    assert.equal(g.enabled, false)
    assert.match(g.reason, /勾选/)
  })

  it('优先级：未保存 > 预览 > 不能发送 > 冷却 > 确认', () => {
    const all = gateIn({ dirty: true, loading: true, consent: false, lockedUntil: 2_000_000, preview: preview({ can_run: false }) })
    assert.match(sendGate(all).reason, /还没保存/)
    assert.match(sendGate({ ...all, dirty: false }).reason, /正在读取/)
    assert.match(sendGate({ ...all, dirty: false, loading: false }).reason, /现在不能发送/)
    assert.match(sendGate({ ...all, dirty: false, loading: false, preview: preview() }).reason, /刚做过一次/)
    assert.match(sendGate({ ...all, dirty: false, loading: false, preview: preview(), lockedUntil: 0 }).reason, /勾选/)
  })
})

const result = (over: Partial<GuiWakeResult> = {}): GuiWakeResult => ({ action: 'resume', host: HOST_A, outcome: 'sent', ...over })

describe('结果与失败的解读', () => {
  it('sent：成功，带上主机给的提醒', () => {
    const v = outcomeView(result({ notes: ['输入框里原先有草稿'] }))
    assert.equal(v.tone, 'ok')
    assert.equal(v.title, '已发送')
    assert.ok(v.lines.some(l => l.includes('输入框里原先有草稿')))
  })

  it('not_sent：什么都没发生，写出原因', () => {
    const v = outcomeView(result({ outcome: 'not_sent', message: '找不到会话行' }))
    assert.equal(v.tone, 'bad')
    assert.equal(v.title, '没有发送')
    assert.ok(v.lines.some(l => l.includes('什么都没有发生')))
    assert.ok(v.lines.includes('找不到会话行'))
  })

  it('unknown：不确定，明确说不要重试、去窗口里核对', () => {
    const v = outcomeView(result({ outcome: 'unknown', message: '主机没有在期限内应答' }))
    assert.equal(v.tone, 'warn')
    const text = v.lines.join('\n')
    assert.match(text, /不要重试/)
    assert.match(text, /核对/)
    assert.match(text, /主机没有在期限内应答/)
  })

  it('read 与不认识的结果：后者按不确定处理', () => {
    assert.equal(outcomeView(result({ outcome: 'read', message: 'ok' })).tone, 'info')
    const odd = outcomeView(result({ outcome: 'weird' }))
    assert.equal(odd.tone, 'warn')
    assert.match(odd.lines.join(''), /不要重试/)
  })

  it('classifyRunFailure：4xx 是没发出去，其余（5xx / 网关 / 超时 / 网络）一律不确定', () => {
    assert.equal(classifyRunFailure({ status: 409 }), 'not_sent')
    assert.equal(classifyRunFailure({ status: 400 }), 'not_sent')
    assert.equal(classifyRunFailure({ status: 429 }), 'not_sent')
    assert.equal(classifyRunFailure({ status: 500 }), 'unknown')
    assert.equal(classifyRunFailure({ status: 502 }), 'unknown')
    assert.equal(classifyRunFailure({ status: 504 }), 'unknown')
    assert.equal(classifyRunFailure({ status: 0 }), 'unknown')
    assert.equal(classifyRunFailure({}), 'unknown')
    assert.equal(classifyRunFailure(null), 'unknown')
  })

  it('failureView：没发出去的写原因；不确定的明确说不要重试', () => {
    const no = failureView({ status: 409, message: '同一个工作流 60 秒内只能尝试一次' })
    assert.equal(no.tone, 'bad')
    assert.ok(no.lines.includes('同一个工作流 60 秒内只能尝试一次'))
    const maybe = failureView({ status: 504, message: '网关超时' })
    assert.equal(maybe.tone, 'warn')
    assert.match(maybe.lines.join(''), /不要重试/)
    assert.equal(failureView({ status: 0 }).tone, 'warn')
  })
})

describe('窗口快照的摘要', () => {
  const probeResult = (probe: GuiWakeResult['probe'], over: Partial<GuiWakeResult> = {}): GuiWakeResult => result({ outcome: 'read', probe, ...over })
  const okProbe = {
    reachable: true,
    browser: 'Chrome/148',
    pages: 1,
    blockers: 0,
    rows_total: 3,
    rows: [{ id: CONV, selected: true, state: 'Completed' }],
    checks: [{ name: 'rows', want: '>=0', got: 3, ok: true }],
    composers: [{ conv: CONV, draft: false }],
  }

  it('一切正常：ok', () => {
    const s = probeSummary(probeResult(okProbe), CONV)
    assert.equal(s.tone, 'ok')
    const text = s.lines.join('\n')
    assert.match(text, /可以连上（Chrome\/148）/)
    assert.match(text, /就是当前选中的会话/)
    assert.match(text, /Completed/)
  })

  it('连不上窗口：bad，并只有这一条', () => {
    const s = probeSummary(probeResult({ reachable: false, pages: 0 }), CONV)
    assert.equal(s.tone, 'bad')
    assert.equal(s.lines.length, 1)
  })

  it('页面数不是 1、有弹窗挡着：warn', () => {
    assert.equal(probeSummary(probeResult({ ...okProbe, pages: 0 }), CONV).tone, 'warn')
    assert.equal(probeSummary(probeResult({ ...okProbe, pages: 2 }), CONV).tone, 'warn')
    const s = probeSummary(probeResult({ ...okProbe, blockers: 1 }), CONV)
    assert.equal(s.tone, 'warn')
    assert.match(s.lines.join(''), /对话框挡着/)
  })

  it('目标会话不在侧栏里：warn；在但没选中：说明发送时会先选中它', () => {
    const missing = probeSummary(probeResult({ ...okProbe, rows: [{ id: 'other' }], rows_total: 40 }), CONV)
    assert.equal(missing.tone, 'warn')
    assert.match(missing.lines.join(''), /没有在侧栏里找到（侧栏共 40 个会话行/)
    const notSelected = probeSummary(probeResult({ ...okProbe, rows: [{ id: CONV, selected: false }] }), CONV)
    assert.equal(notSelected.tone, 'ok')
    assert.match(notSelected.lines.join(''), /先选中它/)
  })

  it('目标会话的输入框里有草稿：warn', () => {
    const s = probeSummary(probeResult({ ...okProbe, composers: [{ conv: CONV, draft: true }] }), CONV)
    assert.equal(s.tone, 'warn')
    assert.match(s.lines.join(''), /草稿/)
  })

  it('选择器自检没通过：warn，最多列 3 项', () => {
    const checks = Array.from({ length: 5 }, (_, i) => ({ name: `c${i}`, want: '=1', got: 0, ok: false }))
    const s = probeSummary(probeResult({ ...okProbe, checks }), CONV)
    assert.equal(s.tone, 'warn')
    const line = s.lines.find(l => l.includes('自检'))!
    assert.match(line, /5 项/)
    assert.match(line, /c2/)
    assert.doesNotMatch(line, /c3（/)
  })

  it('没有目标会话编号时不判断会话行；没带快照时给出提示；不是 read 的结果按结果解读', () => {
    const s = probeSummary(probeResult(okProbe), undefined)
    assert.equal(s.tone, 'ok')
    assert.doesNotMatch(s.lines.join(''), /目标会话/)
    assert.equal(probeSummary(probeResult(undefined), CONV).tone, 'warn')
    const failed = probeSummary(result({ outcome: 'not_sent', message: '窗口里没有 Agents 页' }), CONV)
    assert.equal(failed.tone, 'bad')
  })
})
