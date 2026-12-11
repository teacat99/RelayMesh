// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { GuiNewReadiness, GuiReadyItem, GuiWakeConfig, GuiWakePreview, GuiWakeResult, HostView } from '../../api/terminal'
import {
  GUI_ACTIONS,
  GUI_RECENT_MS,
  GUI_UNKNOWN_COOLDOWN_MS,
  READINESS_NOTE,
  TARGET_ID_RE,
  actionLabel,
  blankTargetDraft,
  classifyRunFailure,
  clearDefaultTarget,
  consentText,
  convRowText,
  cooldownUntilAfter,
  cpuPercent,
  draftFromTarget,
  failureView,
  footerIssues,
  guiHostChoices,
  hasDraftErrors,
  humanSeconds,
  issueText,
  loadLock,
  lockStorage,
  newReadyState,
  outcomeView,
  ownTarget,
  previewChanges,
  previewFingerprint,
  probeSummary,
  procText,
  readinessKey,
  readinessView,
  remainingText,
  removeOwnTarget,
  repoProblem,
  sameDraft,
  savedDraft,
  saveLock,
  sendGate,
  sendLabel,
  setDefaultTarget,
  shortConv,
  targetSourceLabel,
  textLayerLabel,
  upsertOwnTarget,
  validateTargetDraft,
  visibleGateReason,
  visibleWarnings,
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
    const t = issueText({ code: 'no_target', message: '用 PUT /api/v1/terminal/gui-wake/targets 配置' })
    assert.match(t, /目标设置/)
    // 目标设置是面板里「目标设置」这一页，不是「上面」某个看得到的区域（#383 G1/G6）
    assert.doesNotMatch(t, /上面/)
    assert.equal(issueText({ code: 'host_offline', message: '主机离线' }), '主机离线')
  })

  it('visibleWarnings：去掉「唤醒词会作为一条用户消息出现」那条（界面在唤醒词旁单独标一次），其余原样、顺序不变', () => {
    const userMsg = '唤醒词会作为一条用户消息出现在 Cursor 的真实对话里'
    assert.deepEqual(visibleWarnings([userMsg]), [])
    assert.deepEqual(visibleWarnings(['A', userMsg, 'B']), ['A', 'B'])
    assert.deepEqual(visibleWarnings(['A', 'B']), ['A', 'B'])
    assert.deepEqual(visibleWarnings([]), [])
    assert.deepEqual(visibleWarnings(undefined), [])
    // 只按这一句的特征滤，别把别的警告也吞了
    assert.deepEqual(visibleWarnings(['用户消息里带着草稿', '唤醒词是空的']), ['用户消息里带着草稿', '唤醒词是空的'])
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

  it('lockStorage（#383 二期）：冷却记录用本标签页的 sessionStorage；没有（Node / 隐私模式）或取它会抛都是 null，不往外抛', () => {
    const g = globalThis as unknown as { sessionStorage?: unknown }
    const had = Object.prototype.hasOwnProperty.call(g, 'sessionStorage')
    const saved = g.sessionStorage
    try {
      delete g.sessionStorage
      assert.equal(lockStorage(), null, '没有 sessionStorage 就是 null')
      const mem = new MemStorage()
      g.sessionStorage = mem
      assert.equal(lockStorage(), mem, '有就用它（不是 localStorage）')
      // 与 loadLock / saveLock 接起来：写进去读得出来
      saveLock(lockStorage(), WF, 777)
      assert.equal(loadLock(lockStorage(), WF), 777)
      // 浏览器在隐私模式 / 被禁用时，访问 sessionStorage 这个属性本身就会抛
      Object.defineProperty(g, 'sessionStorage', {
        configurable: true,
        get() {
          throw new Error('blocked')
        },
      })
      assert.doesNotThrow(() => lockStorage())
      assert.equal(lockStorage(), null)
    } finally {
      delete g.sessionStorage
      if (had) g.sessionStorage = saved
    }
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
    // 确认框在发送按钮上面、同一个底栏里：话要对得上（#383 G6）
    assert.equal(g.reason, '先勾选上面的确认。')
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

describe('visibleGateReason：灰按钮下面的原因不和别处重复（#383 G5）', () => {
  const issue = { code: 'host_offline', message: '目标主机离线' }
  const why = (over: Partial<SendGateInput> = {}) => {
    const i = gateIn(over)
    return visibleGateReason(i, sendGate(i))
  }

  it('能发送（没有原因）：空', () => {
    assert.equal(why(), '')
  })

  it('预览说不能发送且列了原因：原因在底栏列表里，按钮下面不再写一遍', () => {
    assert.equal(why({ preview: preview({ can_run: false, issues: [issue] }) }), '')
  })

  it('预览说不能发送但没给原因：照写（列表里没有，这是唯一的说明）', () => {
    assert.match(why({ preview: preview({ can_run: false, issues: [] }) }), /没有给出原因/)
  })

  it('没保存 / 读取中：不是预览的原因，照写（即使预览里同时有原因）', () => {
    const bad = preview({ can_run: false, issues: [issue] })
    assert.match(why({ dirty: true, preview: bad }), /还没保存/)
    assert.match(why({ loading: true, preview: bad }), /正在读取/)
    assert.match(why({ preview: null }), /正在读取/)
  })

  it('本地冷却中：剩余时间已经在按钮旁边，不再写同样的倒计时', () => {
    const i = gateIn({ lockedUntil: 1_000_000 + 65_000 })
    assert.match(sendGate(i).reason, /刚做过一次/, '闸门本身仍然给出冷却的原因')
    assert.equal(visibleGateReason(i, sendGate(i)), '')
    // 冷却结束了就不是它
    assert.equal(why({ lockedUntil: 1_000_000 }), '')
  })

  it('冷却之后的原因（新开会话要就绪度、没勾确认）照写', () => {
    assert.match(why({ consent: false }), /勾选/)
    assert.match(why({ action: 'new', newReady: 'none' }), /检查新建会话就绪度/)
  })

  it('发送中：闸门没有原因，所以也没有', () => {
    assert.equal(why({ submitting: true }), '')
  })
})

describe('footerIssues：底栏上的不能发送的原因（#383 G5）', () => {
  const cooldown = { code: 'cooldown', message: '上一次 GUI 唤醒的结果不确定……' }
  const rate = { code: 'rate_interval', message: '两次之间至少隔 …' }
  const offline = { code: 'host_offline', message: '目标主机离线' }

  it('刚得到「结果不确定」：结果横幅已经说了冷却，列表里不再重复那一条', () => {
    assert.deepEqual(footerIssues([cooldown, offline], 'unknown'), [offline])
    assert.deepEqual(footerIssues([cooldown], 'unknown'), [])
  })

  it('别的结果、没有结果（刷新之后）：冷却的原因照常出现；顺序不变；返回的是副本', () => {
    for (const k of ['sent', 'not_sent', '', undefined]) assert.deepEqual(footerIssues([cooldown, rate], k), [cooldown, rate], String(k))
    const src = [offline]
    const out = footerIssues(src, undefined)
    assert.deepEqual(out, src)
    assert.notEqual(out, src)
  })

  it('不确定之后也不吞别的原因（频率限制、主机离线……）', () => {
    assert.deepEqual(footerIssues([rate, offline], 'unknown'), [rate, offline])
  })

  it('没有列表：空', () => {
    assert.deepEqual(footerIssues(undefined, 'unknown'), [])
    assert.deepEqual(footerIssues(null, undefined), [])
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

  it('outcomeView：没有发出去的结果在原因之后写「你要做什么」；已发送 / 不确定 / 只读成功不写', () => {
    const notSent = outcomeView(result({ outcome: 'not_sent', code: 'no_endpoint', message: '连不上 127.0.0.1:9222', advice: '确认 Cursor 开着并带调试端口启动' }))
    assert.equal(notSent.tone, 'bad')
    const at = notSent.lines.indexOf('连不上 127.0.0.1:9222')
    assert.ok(at >= 0 && notSent.lines[at + 1] === '→ 确认 Cursor 开着并带调试端口启动', `建议应紧跟原因：${JSON.stringify(notSent.lines)}`)
    assert.ok(!outcomeView(result({ outcome: 'not_sent', code: 'bad_request', message: 'x' })).lines.some(l => l.startsWith('→')), '没有建议就不写「→」')
    for (const outcome of ['sent', 'unknown', 'read']) {
      assert.ok(!outcomeView(result({ outcome, advice: '不该显示' })).lines.some(l => l.includes('不该显示')), `${outcome} 不显示建议`)
    }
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

// ---------- 新开会话（#326） ----------

const NEW_CONV = '9f8e7d6c-aaaa-bbbb-cccc-ddddeeeeffff'

describe('动作：续聊 / 新开会话（#326）', () => {
  it('两个动作，续聊在前（默认）；各有一句话说明', () => {
    assert.deepEqual(GUI_ACTIONS.map(a => a.id), ['resume', 'new'])
    assert.ok(GUI_ACTIONS.every(a => a.label && a.hint))
    assert.equal(actionLabel('new'), '新开会话')
    assert.equal(actionLabel('resume'), '续聊')
    assert.equal(actionLabel(undefined), '续聊', '旧版 Hub 的结果没有 action：按续聊算')
  })

  it('convRowText：续聊写对话编号（没有就说没有）；新开会话不写旧编号，说明由 Hub 记下新的', () => {
    assert.equal(convRowText(preview(), 'resume'), shortConv(CONV))
    assert.match(convRowText(preview({ conversation_id: '' }), 'resume'), /还没有/)
    assert.match(convRowText(null, 'resume'), /还没有/)
    const fresh = convRowText(preview({ conversation_id: CONV }), 'new')
    assert.match(fresh, /新会话/)
    assert.ok(!fresh.includes(shortConv(CONV)), '新开会话不该显示旧会话的编号')
  })

  it('确认文字与按钮文字按动作区分；发送中两种动作说法一样', () => {
    assert.match(consentText('resume'), /会话、文字与主机/)
    assert.match(consentText('new'), /仓库分组与初始提示词/)
    assert.match(consentText('new'), /模型用量/)
    assert.ok(!consentText('resume').includes('模型用量'))
    assert.equal(sendLabel('resume', false), '发送一次（续聊）')
    assert.equal(sendLabel('new', false), '新开会话并发送一次')
    assert.equal(sendLabel('resume', true), sendLabel('new', true))
    assert.match(sendLabel('new', true), /最多等 1 分钟/)
  })

  it('issueText：新开会话的两个前置条件指向网页上的目标设置，其余原因原样', () => {
    const noRepo = issueText({ code: 'no_repo', message: '给这个目标配置 repo（形如 …）' })
    assert.match(noRepo, /目标设置/)
    assert.match(noRepo, /仓库分组/)
    assert.ok(!noRepo.includes('给这个目标配置 repo'), '不该再指向接口式的说法')
    const plain = issueText({ code: 'plain_new_unsupported', message: '把这个目标的 text_mode 改成 template' })
    assert.match(plain, /目标设置/)
    assert.match(plain, /唤醒词模板/)
    assert.ok(!plain.includes('text_mode'), '网页上不该出现接口字段名')
    assert.equal(issueText({ code: 'live_agent', message: '工作流里已有智能体在运行' }), '工作流里已有智能体在运行')
  })

  it('newReadyState：检查中 > 没结果 > 按语气；只有 ok 是 ok，问号是 warn，红灯与没能完成都是 bad', () => {
    assert.equal(newReadyState(null, false), 'none')
    assert.equal(newReadyState(undefined, false), 'none')
    assert.equal(newReadyState(null, true), 'checking')
    assert.equal(newReadyState({ tone: 'ok' }, true), 'checking', '正在重新检查时，旧结果不放行')
    assert.equal(newReadyState({ tone: 'ok' }, false), 'ok')
    assert.equal(newReadyState({ tone: 'warn' }, false), 'warn')
    assert.equal(newReadyState({ tone: 'bad' }, false), 'bad')
    assert.equal(newReadyState({ tone: 'info' }, false), 'bad', '不认识的语气按没通过算，不放行')
  })

  it('readinessKey：主机与仓库分组任何一样变了，键就变（旧的就绪度结果作废）', () => {
    const k = readinessKey(HOST_A, 'repo:github.com/o/r')
    assert.equal(k, readinessKey(` ${HOST_A} `, ' repo:github.com/o/r '))
    assert.notEqual(k, readinessKey(HOST_B, 'repo:github.com/o/r'))
    assert.notEqual(k, readinessKey(HOST_A, 'repo:github.com/o/other'))
    assert.equal(readinessKey(undefined, undefined), '|')
  })
})

describe('sendGate：新开会话多一道就绪度', () => {
  const newIn = (over: Partial<SendGateInput> = {}) => gateIn({ action: 'new', newReady: 'ok', preview: preview({ action: 'new', conversation_id: '' }), ...over })

  it('就绪度全部就绪 + 其余条件满足：可点', () => {
    assert.deepEqual(sendGate(newIn()), { enabled: true, reason: '' })
  })

  it('还没检查 / 检查中 / 有问号 / 有红灯：都不能发，各自写明怎么办', () => {
    const none = sendGate(newIn({ newReady: 'none' }))
    assert.equal(none.enabled, false)
    assert.match(none.reason, /检查新建会话就绪度/)
    assert.equal(sendGate(newIn({ newReady: undefined })).enabled, false, '缺省按没检查算')
    assert.match(sendGate(newIn({ newReady: 'checking' })).reason, /正在检查/)
    const warn = sendGate(newIn({ newReady: 'warn' }))
    assert.equal(warn.enabled, false)
    assert.match(warn.reason, /读不出来/)
    assert.match(warn.reason, /问号不算通过/)
    const bad = sendGate(newIn({ newReady: 'bad' }))
    assert.equal(bad.enabled, false)
    assert.match(bad.reason, /没通过/)
  })

  it('续聊不看就绪度：newReady 是 bad 也照常可点', () => {
    assert.deepEqual(sendGate(gateIn({ action: 'resume', newReady: 'bad' })), { enabled: true, reason: '' })
    assert.deepEqual(sendGate(gateIn({ newReady: 'none' })), { enabled: true, reason: '' }, '不带 action 的旧调用方按续聊算')
  })

  it('优先级：服务端不能发送 > 冷却 > 就绪度 > 确认', () => {
    const base = newIn({ newReady: 'none', consent: false, lockedUntil: 2_000_000 })
    assert.match(sendGate({ ...base, preview: preview({ action: 'new', can_run: false, issues: [{ code: 'no_repo', message: 'x' }] }) }).reason, /仓库分组/)
    assert.match(sendGate(base).reason, /刚做过一次/)
    assert.match(sendGate({ ...base, lockedUntil: 0 }).reason, /检查新建会话就绪度/)
    assert.match(sendGate({ ...base, lockedUntil: 0, newReady: 'ok' }).reason, /勾选/)
  })

  it('没有仓库分组时预览本身就不能发（no_repo），就绪度再好也不放行', () => {
    const g = sendGate(newIn({ preview: preview({ action: 'new', can_run: false, issues: [{ code: 'no_repo', message: '新开会话要知道在哪个仓库下新建' }] }) }))
    assert.equal(g.enabled, false)
    assert.match(g.reason, /现在不能发送/)
  })
})

describe('新开会话的结果与失败解读', () => {
  const nr = (over: Partial<GuiWakeResult> = {}) => result({ action: 'new', ...over })

  it('sent：写明在仓库分组下新建并发送、带新会话编号（Hub 已记下）、提醒照带；标题与续聊区分', () => {
    const v = outcomeView(nr({ conversation_id: NEW_CONV, notes: ['窗口里选中的会话没有还原'] }))
    assert.equal(v.tone, 'ok')
    assert.equal(v.title, '已新开会话并发送')
    const text = v.lines.join('\n')
    assert.match(text, /仓库分组下新建了一个会话/)
    assert.ok(text.includes(shortConv(NEW_CONV)), '应带新会话的短编号')
    assert.match(text, /Hub 已记下/)
    assert.match(text, /窗口里选中的会话没有还原/)
    assert.ok(!v.lines.some(l => l.includes('输进主机上 Cursor 窗口里的这个会话')), '不该是续聊的说法')
  })

  it('sent 但没读到新会话编号：不编造编号，也不说 Hub 已记下', () => {
    const text = outcomeView(nr()).lines.join('\n')
    assert.ok(!text.includes('新会话编号'))
    assert.ok(!text.includes('Hub 已记下'))
  })

  it('not_sent：没有消息、也没有新会话，写出原因与建议', () => {
    const v = outcomeView(nr({ outcome: 'not_sent', message: '侧栏里找不到这个仓库分组', advice: '先在 Cursor 里打开这个仓库' }))
    assert.equal(v.tone, 'bad')
    assert.equal(v.title, '没有发送')
    assert.ok(v.lines.some(l => l.includes('没有新会话被建出来')))
    assert.ok(v.lines.includes('侧栏里找不到这个仓库分组'))
    assert.ok(v.lines.includes('→ 先在 Cursor 里打开这个仓库'))
  })

  it('unknown：新会话可能已经建出来，不要重试，去窗口里核对有没有新会话与初始提示词', () => {
    const v = outcomeView(nr({ outcome: 'unknown', message: '没有读到发送的证据' }))
    assert.equal(v.tone, 'warn')
    const text = v.lines.join('\n')
    assert.match(text, /新会话可能已经建出来/)
    assert.match(text, /不要重试/)
    assert.match(text, /仓库分组下有没有出现新会话/)
    assert.match(text, /初始提示词/)
    assert.match(text, /没有读到发送的证据/)
  })

  it('续聊的结果（含旧版 Hub 没有 action 的）说法不变', () => {
    const noAction = { host: HOST_A, outcome: 'unknown' } as GuiWakeResult
    assert.match(outcomeView(noAction).lines.join(''), /唤醒词可能已经发出/)
    assert.equal(outcomeView(result({ action: 'resume' })).title, '已发送')
  })

  it('failureView：新开会话不确定时核对的是新会话与初始提示词；缺省与续聊不变', () => {
    const maybe = failureView({ status: 504, message: '网关超时' }, 'new')
    assert.equal(maybe.tone, 'warn')
    const text = maybe.lines.join('')
    assert.match(text, /新会话可能已经建出来/)
    assert.match(text, /不要重试/)
    assert.match(text, /网关超时/)
    assert.match(failureView({ status: 504 }).lines.join(''), /唤醒词可能已经输进窗口/)
    assert.match(failureView({ status: 504 }, 'resume').lines.join(''), /唤醒词可能已经输进窗口/)
    const no = failureView({ status: 409, message: '同一个工作流 60 秒内只能尝试一次' }, 'new')
    assert.equal(no.tone, 'bad', '4xx 是没发出去，与动作无关')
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

  it('选择器自检没通过：warn；结论写成人话（几项、多半是改版了），具体哪几项（最多 3 项）与数字收进详情', () => {
    const checks = Array.from({ length: 5 }, (_, i) => ({ name: `c${i}`, want: '=1', got: 0, ok: false }))
    const s = probeSummary(probeResult({ ...okProbe, checks }), CONV)
    assert.equal(s.tone, 'warn')
    const line = s.lines.find(l => l.includes('自检'))!
    assert.match(line, /5 项/)
    assert.match(line, /Cursor 改版/)
    assert.match(line, /详情/)
    // 技术黑话（检查项的名字、期望与实际）不进结论，只在详情里（#383 G7）
    assert.doesNotMatch(s.lines.join(''), /c0|c1|c2|期望|实际/)
    assert.deepEqual(s.details.slice(0, 3), ['自检「c0」没通过：期望 =1，实际 0', '自检「c1」没通过：期望 =1，实际 0', '自检「c2」没通过：期望 =1，实际 0'])
    assert.equal(s.details[3], '……另有 2 项没通过')
    assert.equal(s.details.length, 4, '最多列 3 项，再加一行「另有几项」')
    assert.doesNotMatch(s.details.join(''), /c3|c4/)
  })

  it('三项以内的自检失败不写「另有」；全部通过时详情是空的', () => {
    const two = probeSummary(probeResult({ ...okProbe, checks: [{ name: 'a', want: '=0', got: 1, ok: false }, { name: 'b', want: '=0', got: 2, ok: false }] }), CONV)
    assert.equal(two.details.length, 2)
    assert.doesNotMatch(two.details.join(''), /另有/)
    assert.deepEqual(probeSummary(probeResult(okProbe), CONV).details, [])
    // 连不上、没有快照、不是 read 的结果也带 details（空数组），界面可以一律读它
    assert.deepEqual(probeSummary(probeResult({ reachable: false, pages: 0 }), CONV).details, [])
    assert.deepEqual(probeSummary(probeResult(undefined), CONV).details, [])
    assert.deepEqual(probeSummary(result({ outcome: 'not_sent', message: 'x' }), CONV).details, [])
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

describe('Cursor 进程指标', () => {
  it('humanSeconds / cpuPercent 与命令行同一套说法', () => {
    const secs: Array<[number, string]> = [
      [0, '0 秒'], [42, '42 秒'], [59, '59 秒'], [60, '1 分钟'], [3599, '59 分钟'], [3600, '1 小时'], [3660, '1 小时 1 分'],
      [86399, '23 小时 59 分'], [86400, '1 天'], [90000, '1 天 1 小时'], [3 * 86400, '3 天'],
    ]
    for (const [n, want] of secs) assert.equal(humanSeconds(n), want, `humanSeconds(${n})`)
    const cpus: Array<[number, string]> = [[0, '0.0%'], [0.04, '0.0%'], [9.94, '9.9%'], [10, '10%'], [87.6, '88%'], [400.4, '400%']]
    for (const [n, want] of cpus) assert.equal(cpuPercent(n), want, `cpuPercent(${n})`)
    assert.equal(cpuPercent(undefined), '0.0%')
  })

  it('procText：运行中给全；刚开始采样不给 CPU；没找到 / 不支持用备注或状态', () => {
    const run = procText({ state: 'running', procs: 14, rss_mb: 2310, uptime_sec: 3 * 3600 + 12 * 60, cpu_now: 3.04, cpu_avg: 87.6, window_sec: 1200 })
    for (const w of ['进程 14 个', '内存 2310 MB', '已运行 3 小时 12 分', 'CPU 当前 3.0%', '最近 20 分钟内平均 88%', '100% = 一个逻辑核']) assert.ok(run.includes(w), `缺少 ${w}：${run}`)
    const warm = procText({ state: 'warming', procs: 3, rss_mb: 175 })
    assert.ok(warm.includes('CPU 还在采样'))
    assert.doesNotMatch(warm, /已运行|平均/)
    assert.equal(procText({ state: 'not_found', note: '没有进程带着调试端口 9222 启动' }), '没有进程带着调试端口 9222 启动')
    assert.equal(procText({ state: 'unsupported' }), 'unsupported')
  })

  it('窗口快照的摘要带上进程指标（有才写）', () => {
    const base: GuiWakeResult = result({ outcome: 'read', probe: { reachable: true, pages: 1, blockers: 0 } })
    const none = probeSummary(base, undefined)
    assert.doesNotMatch(none.lines.join('\n'), /Cursor 进程/)
    assert.doesNotMatch(none.details.join('\n'), /Cursor 进程/)
    const withProc: GuiWakeResult = result({ outcome: 'read', probe: { reachable: true, pages: 1, blockers: 0, proc: { state: 'running', procs: 5, rss_mb: 900, cpu_now: 12, cpu_avg: 30, window_sec: 600 } } })
    const got = probeSummary(withProc, undefined)
    // 进程指标是技术细节：在详情里，不在给人看的结论里（#383 G7）
    assert.match(got.details.join('\n'), /Cursor 进程：进程 5 个，内存 900 MB/)
    assert.doesNotMatch(got.lines.join('\n'), /Cursor 进程/)
  })
})

describe('新建会话就绪度', () => {
  const item = (id: string, state: string, over: Partial<GuiReadyItem> = {}): GuiReadyItem => ({ id, label: `条件 ${id}`, state, ...over })
  const allOk = ['endpoint', 'page', 'sidebar', 'repo_group', 'new_button', 'dialog', 'selection', 'foreground_draft', 'orphan_editor'].map(id => item(id, 'ok'))
  const readiness = (over: Partial<GuiNewReadiness> = {}): GuiNewReadiness => ({
    repo: 'repo:github.com/o/r',
    ready: true,
    level: 1,
    rows: 12,
    running: 2,
    items: allOk,
    ...over,
  })
  const withReadiness = (rd: GuiNewReadiness | undefined, over: Partial<GuiWakeResult> = {}): GuiWakeResult => result({ outcome: 'read', probe: { reachable: true, pages: 1 }, readiness: rd, ...over })

  it('没带 readiness（没给 repo）：不画', () => {
    assert.equal(readinessView(withReadiness(undefined)), null)
    assert.equal(readinessView(null), null)
    assert.equal(readinessView(undefined), null)
  })

  it('全绿：ok，逐项列出，带会话行数与固定的提醒', () => {
    const v = readinessView(withReadiness(readiness()))!
    assert.equal(v.tone, 'ok')
    assert.equal(v.title, '新建会话就绪度：都就绪')
    assert.equal(v.lights.length, 9)
    assert.ok(v.lights.every(l => l.state === 'ok' && l.advice === ''))
    assert.deepEqual(v.footer, ['会话行：侧栏共 12 行，其中 2 行在运行'])
    assert.equal(v.note, READINESS_NOTE)
    assert.match(v.note, /不保证新会话落在你想要的目录/)
  })

  it('有红灯：bad，红灯带「你要做什么」，绿灯与问号不带建议', () => {
    const items = allOk.map(it => (it.id === 'repo_group' ? item('repo_group', 'fail', { code: 'repo_not_found', detail: '侧栏里没有这个分组', advice: '先在 Cursor 里打开那个仓库' }) : it.id === 'selection' ? item('selection', 'unknown', { advice: '不该显示' }) : it))
    const v = readinessView(withReadiness(readiness({ ready: false, items })))!
    assert.equal(v.tone, 'bad')
    assert.equal(v.title, '新建会话就绪度：1 项没通过')
    const red = v.lights.find(l => l.id === 'repo_group')!
    assert.equal(red.state, 'fail')
    assert.equal(red.advice, '先在 Cursor 里打开那个仓库')
    assert.equal(red.detail, '侧栏里没有这个分组')
    assert.equal(v.lights.find(l => l.id === 'selection')!.advice, '', '问号不显示建议')
    assert.equal(v.lights.filter(l => l.advice).length, 1)
  })

  it('没有红灯但有问号：warn，不能写成「都就绪」', () => {
    const items = allOk.map(it => (it.id === 'foreground_draft' ? item('foreground_draft', 'unknown', { detail: '这台主机的 Agent 较旧，读不出来' }) : it))
    const v = readinessView(withReadiness(readiness({ ready: false, level: 0, rows: 0, running: 0, items })))!
    assert.equal(v.tone, 'warn')
    assert.match(v.title, /没有红灯，但有 1 项这次读不出来/)
    assert.doesNotMatch(v.title, /都就绪/)
    assert.equal(v.lights.find(l => l.id === 'foreground_draft')!.state, 'unknown')
  })

  it('不认识的状态按问号算（新版 Hub 加了状态也不会被画成通过）', () => {
    const v = readinessView(withReadiness(readiness({ ready: false, items: [item('endpoint', 'ok'), item('page', 'weird')] })))!
    assert.equal(v.lights[1].state, 'unknown')
    assert.equal(v.tone, 'warn')
  })

  it('旧 Agent（level 0）：不报运行行数，也不编造', () => {
    const v = readinessView(withReadiness(readiness({ level: 0, rows: 7, running: 0 })))!
    assert.deepEqual(v.footer, ['会话行：侧栏共 7 行（这台主机的 Agent 较旧，不报其中有几行在运行）'])
    const none = readinessView(withReadiness(readiness({ level: 0, rows: 0 })))!
    assert.deepEqual(none.footer, [])
  })

  it('整次检查没能完成：bad，不列灯，写出主机的原话与「你要做什么」', () => {
    const rd = readiness({ ready: false, code: 'gui_disabled', advice: '让主机所有者运行 relaymesh-agent gui-wake enable', items: allOk.map(it => item(it.id, 'unknown')) })
    const v = readinessView(withReadiness(rd, { message: '这台主机没有开 GUI 唤醒' }))!
    assert.equal(v.tone, 'bad')
    assert.equal(v.title, '没能完成检查（gui_disabled）')
    assert.equal(v.advice, '让主机所有者运行 relaymesh-agent gui-wake enable')
    assert.deepEqual(v.lights, [])
    assert.deepEqual(v.footer, ['这台主机没有开 GUI 唤醒'])
  })

  it('缺 label 的项用编号顶替；有进程指标时写在最后', () => {
    const rd = readiness({ items: [{ id: 'endpoint', state: 'ok' }] })
    const r = withReadiness(rd, { probe: { reachable: true, pages: 1, proc: { state: 'warming', procs: 2, rss_mb: 300 } } })
    const v = readinessView(r)!
    assert.equal(v.lights[0].label, 'endpoint')
    assert.equal(v.footer.length, 2)
    assert.match(v.footer[1], /^Cursor 进程：进程 2 个，内存 300 MB；CPU 还在采样/)
  })
})
