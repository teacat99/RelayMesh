// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { InboxConfig, InboxConfigView, QueuedFeedback } from '../api/types'
import {
  COMPACT_AGE_MAX_CHARS,
  COMPACT_AGE_MAX_DAYS,
  EXPIRE_ROUND_GRACE_MS,
  EXPIRE_WARN_MS,
  RETENTION_PRESETS,
  agentActivity,
  ago,
  appendDescription,
  appendPlaceholder,
  appendedToast,
  compactAge,
  expireHint,
  hasLiveItems,
  hookInstallCommand,
  hookInstallCommands,
  hookStatus,
  inboxChipView,
  inboxDotClass,
  inboxIconClass,
  inboxSegmentView,
  inboxStatus,
  layersSummary,
  reminderNote,
  remindsAgent,
  requeuedToast,
  retentionLabel,
  retractedToast,
  shQuote,
  stateOf,
  validRetentionHours,
  viaLabel,
} from './inbox'

const NOW = Date.parse('2026-10-09T12:00:00Z')
const at = (secondsAgo: number) => new Date(NOW - secondsAgo * 1000).toISOString()

const item = (over: Partial<QueuedFeedback> = {}): QueuedFeedback => ({
  id: 1,
  workflow_id: 'wf',
  response_text: '把按钮改成蓝色',
  status: 'pending',
  created_at: at(30),
  updated_at: at(30),
  ...over,
})

const allOn: InboxConfig = { enabled: true, receipt_hint: true, hooks: true, prompt_clause: true }
const view = (over: Partial<InboxConfig> = {}, envOff = false): InboxConfigView => {
  const saved = { ...allOn, ...over }
  return { ...saved, env_off: envOff, effective: envOff ? { ...saved, enabled: false } : saved }
}

describe('stateOf', () => {
  it('服务端给出的 state 优先', () => {
    assert.equal(stateOf(item({ state: 'delivered' })), 'delivered')
    assert.equal(stateOf(item({ state: 'retracted', status: 'revoked' })), 'retracted')
  })
  it('旧服务端没有 state 时按 status 与时间戳推导', () => {
    assert.equal(stateOf(item()), 'queued')
    assert.equal(stateOf(item({ delivered_at: at(5) })), 'delivered')
    assert.equal(stateOf(item({ status: 'consumed' })), 'acked')
    assert.equal(stateOf(item({ status: 'revoked' })), 'revoked')
    assert.equal(stateOf(item({ status: 'revoked', delivered_at: at(5) })), 'retracted')
  })
})

describe('ago', () => {
  it('分档说成人话', () => {
    assert.equal(ago(at(2), NOW), '刚刚')
    assert.equal(ago(at(30), NOW), '30 秒前')
    assert.equal(ago(at(3 * 60), NOW), '3 分钟前')
    assert.equal(ago(at(2 * 3600), NOW), '2 小时前')
    assert.equal(ago(at(3 * 86400), NOW), '3 天前')
  })
  it('空值与坏值返回空串；时钟略微超前不出现负数', () => {
    assert.equal(ago(undefined, NOW), '')
    assert.equal(ago(null, NOW), '')
    assert.equal(ago('not a date', NOW), '')
    assert.equal(ago(at(-20), NOW), '刚刚')
  })
})

describe('inboxStatus', () => {
  it('已排队：一个勾，可撤回；没有提醒时说明在等什么', () => {
    const s = inboxStatus(item(), NOW)
    assert.deepEqual([s.stage, s.ticks, s.tone, s.canRetract], ['queued', 1, 'pending', true])
    assert.equal(s.label, '已排队')
    assert.match(s.detail, /等待 Agent 下次调用/)
    assert.equal(s.retractLabel, '撤回指令')
    assert.equal(s.badge, '待 AI 提取')
  })
  it('已排队但被提醒过：说明提醒了几次、提示行有没有出现', () => {
    const s = inboxStatus(item({ notified_count: 2, receipt_hint_at: at(70) }), NOW)
    assert.match(s.detail, /hook 已提醒 2 次/)
    assert.match(s.detail, /回执提示行已出现过（1 分钟前）/)
  })
  it('已排队但被提醒过：撤回按钮写明会通知 Agent（它知道有这条，撤回时服务端会告知它忽略，#199）', () => {
    for (const over of [{ notified_count: 1 }, { receipt_hint_at: at(70) }, { notified_count: 2, receipt_hint_at: at(70) }]) {
      const s = inboxStatus(item(over), NOW)
      assert.equal(s.retractLabel, '撤回并通知 Agent', JSON.stringify(over))
      assert.match(s.retractTitle, /提醒过/)
      assert.match(s.retractTitle, /告诉它忽略/)
      assert.equal(s.canRetract, true)
    }
    // 没被提醒过：仍是普通的「撤回指令」，Agent 完全不知道这条，不会有任何告知
    for (const over of [{}, { notified_count: 0 }]) {
      const s = inboxStatus(item(over), NOW)
      assert.equal(s.retractLabel, '撤回指令', JSON.stringify(over))
      assert.doesNotMatch(s.retractTitle, /告诉它忽略/)
    }
  })
  it('已读取：两个勾，说明经哪条路径，撤回要通知 Agent', () => {
    const s = inboxStatus(item({ state: 'delivered', delivered_at: at(120), delivered_via: 'receipt' }), NOW)
    assert.deepEqual([s.stage, s.ticks, s.tone, s.canRetract], ['delivered', 2, 'read', true])
    assert.match(s.detail, /经回执末尾的 inbox: 提示行读取/)
    assert.match(s.detail, /2 分钟前/)
    assert.match(s.detail, /等待确认/)
    assert.equal(s.retractLabel, '撤回并通知 Agent')
    assert.match(s.retractTitle, /告诉它忽略/)
    assert.equal(s.badge, 'AI 已读取')
  })
  it('已确认：三个勾，不能再撤回', () => {
    const s = inboxStatus(item({ state: 'acked', status: 'consumed', delivered_via: 'hook', acked_at: at(45) }), NOW)
    assert.deepEqual([s.stage, s.ticks, s.tone, s.canRetract], ['acked', 3, 'done', false])
    assert.match(s.detail, /hook/)
    assert.match(s.detail, /45 秒前确认/)
    assert.equal(s.retractLabel, '')
    assert.equal(s.badge, 'AI 已接收')
  })
  it('已过期：没有勾，不能撤回，说明没有被读到', () => {
    const s = inboxStatus(item({ state: 'expired', status: 'expired' }), NOW)
    assert.deepEqual([s.stage, s.ticks, s.tone, s.canRetract], ['expired', 0, 'muted', false])
    assert.equal(s.badge, '已过期')
    assert.match(s.detail, /没有读到/)
    // 旧服务端没有 state 字段时按 status 推导
    assert.equal(stateOf(item({ status: 'expired' })), 'expired')
  })
  it('每条路径都有文案', () => {
    for (const via of ['hook', 'receipt', 'tool', 'feedback'] as const) {
      assert.ok(viaLabel(via).length > 3, via)
    }
    assert.equal(viaLabel(''), '已读取')
    assert.equal(viaLabel(undefined), '已读取')
  })
  it('reminderNote 没有任何提醒时为空', () => {
    assert.equal(reminderNote({}, NOW), '')
    assert.equal(reminderNote({ notified_count: 0 }, NOW), '')
  })
})

describe('agentActivity', () => {
  it('按新鲜度分档', () => {
    assert.deepEqual(agentActivity(at(8), NOW), { text: '8 秒前', level: 'active' })
    assert.deepEqual(agentActivity(at(4 * 60), NOW), { text: '4 分钟前', level: 'recent' })
    assert.deepEqual(agentActivity(at(2 * 3600), NOW), { text: '2 小时前', level: 'idle' })
  })
  it('没有记录时明说（服务重启后内存清空）', () => {
    for (const v of [null, undefined, '', 'garbage']) {
      const a = agentActivity(v as string | null | undefined, NOW)
      assert.equal(a.level, 'unknown')
      assert.match(a.text, /暂无记录/)
    }
  })
})

describe('layersSummary', () => {
  it('全开', () => {
    const s = layersSummary(view())
    assert.equal(s.mode, 'on')
    assert.equal(s.text, '提醒方式：回执提示行 · 编辑器 hook · 提示词条款')
  })
  it('部分开启', () => {
    const s = layersSummary(view({ hooks: false }))
    assert.equal(s.mode, 'partial')
    assert.equal(s.text, '提醒方式：回执提示行 · 提示词条款')
  })
  it('总开关关闭、三层全关、环境变量强制关闭各有说明', () => {
    assert.equal(layersSummary(view({ enabled: false })).mode, 'off')
    assert.match(layersSummary(view({ enabled: false })).text, /下次发起交互时带走/)
    const none = layersSummary(view({ receipt_hint: false, hooks: false, prompt_clause: false }))
    assert.equal(none.mode, 'off')
    assert.match(none.text, /仍可主动读取/)
    const env = layersSummary(view({}, true))
    assert.equal(env.mode, 'env-off')
    assert.match(env.text, /RELAYMESH_INBOX=off/)
  })
  it('还没取到配置时不显示任何东西', () => {
    assert.equal(layersSummary(null).text, '')
    assert.equal(layersSummary(undefined).text, '')
  })
})

describe('toasts', () => {
  it('提醒开着时告诉用户 Agent 会收到提示；全关时回到旧说法', () => {
    assert.match(appendedToast(view()), /会收到提示/)
    assert.match(appendedToast(view({ hooks: false })), /会收到提示/)
    assert.match(appendedToast(view({ receipt_hint: false, hooks: false })), /发起交互时秒回/)
    assert.match(appendedToast(view({ enabled: false })), /发起交互时秒回/)
    assert.match(appendedToast(view({}, true)), /发起交互时秒回/)
    assert.match(appendedToast(null), /发起交互时秒回/)
  })
  it('读后撤回要说明会通知 Agent', () => {
    assert.match(retractedToast(true), /告知忽略/)
    assert.doesNotMatch(retractedToast(false), /告知/)
    assert.doesNotMatch(retractedToast(undefined), /告知/)
  })
})

describe('输入框文案随提醒开关变化', () => {
  it('remindsAgent：提示行或 hook 至少开一个，且总开关与环境变量都放行', () => {
    assert.equal(remindsAgent(view()), true)
    assert.equal(remindsAgent(view({ hooks: false })), true)
    assert.equal(remindsAgent(view({ receipt_hint: false })), true)
    assert.equal(remindsAgent(view({ receipt_hint: false, hooks: false })), false)
    assert.equal(remindsAgent(view({ prompt_clause: false, receipt_hint: false, hooks: false })), false)
    assert.equal(remindsAgent(view({ enabled: false })), false)
    assert.equal(remindsAgent(view({}, true)), false)
    assert.equal(remindsAgent(null), false)
  })
  it('开着提醒时说明 Agent 会收到提示；否则保持原来的说法', () => {
    assert.match(appendDescription(view()), /收到提示/)
    assert.match(appendPlaceholder(view()), /收到提示/)
    for (const cfg of [view({ enabled: false }), view({}, true), null]) {
      assert.match(appendDescription(cfg), /下次发起交互时秒回/)
      assert.doesNotMatch(appendDescription(cfg), /收到提示/)
      assert.match(appendPlaceholder(cfg), /下次发起交互时直接秒回/)
      assert.doesNotMatch(appendPlaceholder(cfg), /收到提示/)
    }
  })
})

describe('hasLiveItems', () => {
  it('只有已确认的条目时不必再轮询', () => {
    assert.equal(hasLiveItems([]), false)
    assert.equal(hasLiveItems([item({ state: 'acked', status: 'consumed' })]), false)
    assert.equal(hasLiveItems([item({ state: 'expired', status: 'expired' })]), false)
    assert.equal(hasLiveItems([item({ state: 'acked', status: 'consumed' }), item({ id: 2 })]), true)
    assert.equal(hasLiveItems([item({ state: 'delivered' })]), true)
  })
})

describe('inboxChipView', () => {
  const base = { hookSeenAt: at(20), activityAt: at(8), items: [] as QueuedFeedback[], nowMs: NOW }

  it('配置还没取到时不显示', () => {
    assert.equal(inboxChipView({ ...base, cfg: null }), null)
    assert.equal(inboxChipView({ ...base, cfg: undefined }), null)
  })

  it('hook 来过：按钮上写它最近一次来问的时间，指示灯随新鲜度分级', () => {
    const a = inboxChipView({ ...base, cfg: view() })!
    assert.deepEqual([a.level, a.text], ['active', 'hook 20 秒前'])
    assert.equal(inboxChipView({ ...base, cfg: view(), hookSeenAt: at(300) })!.level, 'recent')
    const idle = inboxChipView({ ...base, cfg: view(), hookSeenAt: at(3 * 3600) })!
    assert.deepEqual([idle.level, idle.text], ['idle', 'hook 3 小时前'])
  })

  it('hook 层开着却从没来过：提示还没装', () => {
    const v = inboxChipView({ ...base, cfg: view(), hookSeenAt: null })!
    assert.deepEqual([v.level, v.text], ['none', 'hook 未装'])
    assert.match(v.title, /还没收到过查询/)
  })

  it('hook 层关了：按钮只当收件箱入口，来过的标成已静音', () => {
    const never = inboxChipView({ ...base, cfg: view({ hooks: false }), hookSeenAt: null })!
    assert.deepEqual([never.level, never.text], ['off', '收件箱'])
    const muted = inboxChipView({ ...base, cfg: view({ hooks: false }), hookSeenAt: at(30) })!
    assert.deepEqual([muted.level, muted.text], ['muted', '收件箱'])
  })

  it('提醒整体关了（总开关、三层全关、环境变量）都写「提醒已关」', () => {
    const allOff = view({ receipt_hint: false, hooks: false, prompt_clause: false })
    for (const cfg of [view({ enabled: false }), allOff, view({}, true)]) {
      const v = inboxChipView({ ...base, cfg })!
      assert.deepEqual([v.level, v.text], ['off', '提醒已关'])
    }
  })

  it('统计排队中与待确认的条数；已确认、已过期的不计，悬停提示带上关键状态', () => {
    const items = [
      item({ id: 1 }),
      item({ id: 2 }),
      item({ id: 3, state: 'delivered' }),
      item({ id: 4, state: 'acked', status: 'consumed' }),
      item({ id: 5, state: 'expired', status: 'expired' }),
    ]
    const v = inboxChipView({ ...base, cfg: view(), items })!
    assert.deepEqual([v.queued, v.delivered], [2, 1])
    assert.match(v.title, /Agent 最近一次与 RelayMesh 交互：8 秒前/)
    assert.match(v.title, /提醒方式：回执提示行 · 编辑器 hook · 提示词条款/)
    assert.match(v.title, /排队中 2 条，已读取待确认 1 条/)
    assert.doesNotMatch(inboxChipView({ ...base, cfg: view() })!.title, /排队中/)
  })

  it('没有 Agent 活动记录时明说', () => {
    const v = inboxChipView({ ...base, cfg: view(), activityAt: null })!
    assert.match(v.title, /暂无交互记录/)
  })
})

describe('compactAge：状态条里收件箱段的紧凑时间（#375，Q322 a）', () => {
  const age = (seconds: number) => compactAge(at(seconds), NOW)

  it('边界表：秒 → 分 → 时 → 天各自在整点进位，向下取整，不补零', () => {
    const table: Array<[number, string]> = [
      [0, '0s'],
      [1, '1s'],
      [3, '3s'],
      [42, '42s'],
      [59, '59s'],
      [60, '1m'],
      [119, '1m'],
      [120, '2m'],
      [5 * 60, '5m'],
      [59 * 60, '59m'],
      [59 * 60 + 59, '59m'],
      [60 * 60, '1h'],
      [3 * 3600, '3h'],
      [23 * 3600, '23h'],
      [24 * 3600 - 1, '23h'],
      [24 * 3600, '1d'],
      [2 * 86400, '2d'],
      [98 * 86400 + 86399, '98d'],
      [99 * 86400, '99d'],
    ]
    for (const [sec, want] of table) assert.equal(age(sec), want, `${sec} 秒前`)
  })

  it('99 天封顶：再久也写 99d，宽度不再变', () => {
    assert.equal(COMPACT_AGE_MAX_DAYS, 99)
    for (const days of [100, 101, 365, 3650]) assert.equal(age(days * 86400), '99d', `${days} 天前`)
  })

  it('未来的时间（时钟略有偏差）当作刚刚；空与无法解析的返回空串（由调用方决定写什么）', () => {
    assert.equal(compactAge(new Date(NOW + 5000).toISOString(), NOW), '0s')
    assert.equal(compactAge(new Date(NOW + 3 * 86400_000).toISOString(), NOW), '0s')
    for (const bad of [null, undefined, '', 'not-a-time', '2026-13-45']) assert.equal(compactAge(bad, NOW), '', String(bad))
  })

  it('任何时间长度都是「一到两位数字 + 一个单位字母」，最多 3 个字符', () => {
    assert.equal(COMPACT_AGE_MAX_CHARS, 3)
    for (const sec of [0, 9, 10, 59, 60, 599, 600, 3599, 3600, 86399, 86400, 99 * 86400, 100 * 86400, 5000 * 86400]) {
      const text = age(sec)
      assert.match(text, /^\d{1,2}[smhd]$/, `${sec} 秒前：${text}`)
      assert.ok(text.length <= COMPACT_AGE_MAX_CHARS)
    }
  })

  it('随时间单调：时间越久，数值在同一单位内不减，进位后单位只会变大', () => {
    const rank = { s: 0, m: 1, h: 2, d: 3 } as const
    let prevRank = -1
    let prevValue = -1
    for (let sec = 0; sec <= 101 * 86400; sec += sec < 7200 ? 7 : 997) {
      const text = age(sec)
      const unit = text.slice(-1) as keyof typeof rank
      const value = Number(text.slice(0, -1))
      assert.ok(rank[unit] >= prevRank, `${sec} 秒前（${text}）单位不能退回`)
      if (rank[unit] === prevRank) assert.ok(value >= prevValue, `${sec} 秒前（${text}）数值不能减小`)
      prevRank = rank[unit]
      prevValue = value
    }
  })
})

describe('inboxSegmentView：状态条里的收件箱段', () => {
  const base = { hookSeenAt: at(20), activityAt: at(8), items: [] as QueuedFeedback[], nowMs: NOW }

  it('配置还没取到：整段不出现', () => {
    assert.equal(inboxSegmentView({ ...base, cfg: null }), null)
    assert.equal(inboxSegmentView({ ...base, cfg: undefined }), null)
  })

  it('hook 来问过（一分钟 / 十分钟 / 更久）：时间用紧凑写法，级别与原来的 hook 条一致', () => {
    const cases: Array<[number, string, string]> = [
      [0, 'active', '0s'],
      [20, 'active', '20s'],
      [59, 'active', '59s'],
      [60, 'recent', '1m'],
      [599, 'recent', '9m'],
      [600, 'idle', '10m'],
      [3 * 3600, 'idle', '3h'],
      [2 * 86400, 'idle', '2d'],
    ]
    for (const [sec, level, time] of cases) {
      const v = inboxSegmentView({ ...base, cfg: view(), hookSeenAt: at(sec) })!
      assert.deepEqual([v.level, v.time], [level, time], `${sec} 秒前`)
      assert.equal(v.level, inboxChipView({ ...base, cfg: view(), hookSeenAt: at(sec) })!.level, '级别与 inboxChipView 同一套')
    }
  })

  it('hook 层开着却从没来过：图标偏红、时间位写 --；来过但被静音、提醒整体关了：只留图标，不写时间（那不是「活着」的信号）', () => {
    const none = inboxSegmentView({ ...base, cfg: view(), hookSeenAt: null })!
    assert.deepEqual([none.level, none.time], ['none', '--'])
    const muted = inboxSegmentView({ ...base, cfg: view({ hooks: false }), hookSeenAt: at(30) })!
    assert.deepEqual([muted.level, muted.time], ['muted', ''])
    const never = inboxSegmentView({ ...base, cfg: view({ hooks: false }), hookSeenAt: null })!
    assert.deepEqual([never.level, never.time], ['off', ''])
    for (const cfg of [view({ enabled: false }), view({}, true)]) {
      const off = inboxSegmentView({ ...base, cfg })!
      assert.deepEqual([off.level, off.time], ['off', ''])
    }
  })

  it('hook 来问的时间比本机时钟还晚（两端时钟略有偏差）：写 0s，不出现负数或空白；无法解析的时间按「没来过」处理', () => {
    const future = inboxSegmentView({ ...base, cfg: view(), hookSeenAt: new Date(NOW + 9000).toISOString() })!
    assert.deepEqual([future.level, future.time], ['active', '0s'])
    const garbage = inboxSegmentView({ ...base, cfg: view(), hookSeenAt: 'not-a-time' })!
    assert.deepEqual([garbage.level, garbage.time], ['none', '--'])
  })

  it('排队中的条数给角标，待确认只在 delivered / 悬停提示里；已确认与已过期的都不计', () => {
    const items = [
      item({ id: 1 }),
      item({ id: 2 }),
      item({ id: 3, state: 'delivered' }),
      item({ id: 4, state: 'acked', status: 'consumed' }),
      item({ id: 5, state: 'expired', status: 'expired' }),
    ]
    const v = inboxSegmentView({ ...base, cfg: view(), items })!
    assert.deepEqual([v.queued, v.delivered], [2, 1])
    assert.match(v.title, /排队中 2 条，已读取待确认 1 条/)
    assert.match(v.label, /待提取 2/)
    assert.doesNotMatch(v.label, /待确认/)
    const quiet = inboxSegmentView({ ...base, cfg: view() })!
    assert.deepEqual([quiet.queued, quiet.delivered], [0, 0])
    assert.doesNotMatch(quiet.label, /待提取/)
  })

  it('读屏用的 label 是不带换行的一句话；悬停提示沿用原来 hook 条的说明（hook 状态、提醒方式、Agent 活动）', () => {
    const v = inboxSegmentView({ ...base, cfg: view() })!
    assert.equal(v.label, '收件箱 hook 20 秒前')
    assert.doesNotMatch(v.label, /\n/)
    assert.match(v.title, /编辑器 hook 最近一次查询：20 秒前/)
    assert.match(v.title, /Agent 最近一次与 RelayMesh 交互：8 秒前/)
    assert.equal(inboxSegmentView({ ...base, cfg: view(), hookSeenAt: null })!.label, '收件箱 hook 未装')
    assert.equal(inboxSegmentView({ ...base, cfg: view({ enabled: false }) })!.label, '收件箱 提醒已关')
  })
})

describe('收件箱图标与小圆点的颜色（承接原来那颗圆点的语义）', () => {
  it('图标：一分钟内绿 / 十分钟内琥珀 / 更久灰 / 没装偏红 / 已静音与已关淡灰', () => {
    assert.equal(inboxIconClass('active'), 'text-emerald-500')
    assert.equal(inboxIconClass('recent'), 'text-amber-500')
    assert.equal(inboxIconClass('idle'), 'text-muted-foreground')
    assert.equal(inboxIconClass('none'), 'text-destructive/80')
    assert.equal(inboxIconClass('muted'), 'text-muted-foreground/50')
    assert.equal(inboxIconClass('off'), 'text-muted-foreground/50')
  })

  it('浮层里几行前面的小圆点：与原来 hook 条的同名函数一致（active 脉动、recent 琥珀、none 偏红，其余灰）', () => {
    assert.equal(inboxDotClass('active'), 'bg-emerald-500 animate-pulse')
    assert.equal(inboxDotClass('recent'), 'bg-amber-500')
    assert.equal(inboxDotClass('none'), 'bg-destructive/70')
    for (const level of ['idle', 'muted', 'off', 'hidden', 'unknown']) assert.equal(inboxDotClass(level), 'bg-muted-foreground/50', level)
  })
})

describe('hookStatus', () => {
  it('没有配置时不显示', () => {
    assert.equal(hookStatus(at(5), null, NOW).level, 'hidden')
  })

  it('hook 层开着却从没来过：提示多半没装，并给出安装入口', () => {
    const v = hookStatus(null, view(), NOW)
    assert.equal(v.level, 'none')
    assert.equal(v.showInstall, true)
    assert.match(v.text, /还没收到过查询/)
    assert.equal(hookStatus('不是时间', view(), NOW).level, 'none')
  })

  it('来过：按多久以前分级，写明时间，不再给安装入口', () => {
    const a = hookStatus(at(20), view(), NOW)
    assert.deepEqual([a.level, a.showInstall], ['active', false])
    assert.match(a.text, /最近一次查询：20 秒前/)
    assert.equal(hookStatus(at(300), view(), NOW).level, 'recent')
    const idle = hookStatus(at(3 * 3600), view(), NOW)
    assert.equal(idle.level, 'idle')
    assert.match(idle.text, /3 小时前/)
  })

  it('hook 层或总开关关了：从没来过就不显示；来过则说明已静音、不再提醒', () => {
    for (const off of [view({ hooks: false }), view({ enabled: false }), view({}, true)]) {
      assert.equal(hookStatus(null, off, NOW).level, 'hidden')
      const muted = hookStatus(at(30), off, NOW)
      assert.equal(muted.level, 'muted')
      assert.equal(muted.showInstall, false)
      assert.match(muted.text, /已关闭/)
    }
  })
})

describe('安装命令', () => {
  it('shQuote 把单引号转义成 POSIX 能读懂的样子', () => {
    assert.equal(shQuote('wf-1'), `'wf-1'`)
    assert.equal(shQuote(`it's`), `'it'\\''s'`)
    assert.equal(shQuote('a b;rm -rf /'), `'a b;rm -rf /'`)
  })

  it('命令走 install.sh 一键安装 Go hook；地址末尾的斜杠与工作流里的引号都不会破坏命令', () => {
    const cmd = hookInstallCommand('http://hub.local:18775/', 'relaymesh-continuation')
    assert.ok(cmd.includes('/hooks/cursor/install.sh'))
    assert.ok(cmd.includes("RELAYMESH_HOOK_INSTALL_BASE='http://hub.local:18775'"))
    assert.ok(cmd.includes("--workflow 'relaymesh-continuation'"))
    const tricky = hookInstallCommand('https://hub.example', `x'; touch /tmp/pwned; '`)
    assert.ok(tricky.includes(`--workflow 'x'\\''; touch /tmp/pwned; '\\'''`), tricky)
  })

  it('命令里不含任何令牌字样', () => {
    assert.doesNotMatch(hookInstallCommand('https://hub.example', 'wf'), /token|bearer|rm-/i)
  })

  it('只提供 Go 二进制的安装命令，没有 Python 备用', () => {
    const cmds = hookInstallCommands('https://hub.example', 'wf')
    assert.deepEqual(Object.keys(cmds).sort(), ['github', 'grok', 'primary', 'windows'])
    for (const v of Object.values(cmds)) assert.doesNotMatch(String(v), /python|\.py\b/i)
  })

  it('Grok 主机的命令：同一个安装脚本，转交 --grok（用户级，与工作流无关），不带令牌', () => {
    const cmds = hookInstallCommands('http://hub.local:18775/', `x'; touch /tmp/pwned; '`)
    assert.equal(
      cmds.grok,
      "curl -fsSL 'http://hub.local:18775/hooks/cursor/install.sh' | RELAYMESH_HOOK_INSTALL_BASE='http://hub.local:18775' sh -s -- --grok",
    )
    assert.doesNotMatch(String(cmds.grok), /--workflow|token|bearer|rm-|pwned/i)
    // 项目级那条保持原样：Grok 命令是追加的，不改它。
    assert.ok(cmds.primary.endsWith(" sh -s -- --workflow 'x'\\''; touch /tmp/pwned; '\\'''"), cmds.primary)
  })
})

// ---- Q257 c：未被读到的追加保留多久（设置项）、快过期提示、过期后重新排队 ----

describe('expireHint：快过期的黄色提示', () => {
  const H = 3600 * 1000
  const M = 60 * 1000
  const exp = (leftMs: number) => ({ expires_at: new Date(NOW + leftMs).toISOString() })

  it('没有到期时间（永不过期 / 已读 / 已确认 / 旧服务端）、时间解析不了、还早于 24 小时：都不提示', () => {
    assert.equal(expireHint({}, NOW), '')
    assert.equal(expireHint({ expires_at: null }, NOW), '')
    assert.equal(expireHint({ expires_at: '不是时间' }, NOW), '')
    assert.equal(expireHint(exp(24 * H + 1000), NOW), '')
    assert.equal(expireHint(exp(7 * 24 * H), NOW), '')
  })
  it('24 小时整就开始提示；小时数向上取整（刚创建的 6 小时保留期显示「6 小时」，不是「5 小时」）', () => {
    assert.equal(EXPIRE_WARN_MS, 24 * H)
    assert.equal(expireHint(exp(24 * H), NOW), '还没被智能体读到，将在 24 小时后过期')
    assert.equal(expireHint(exp(23 * H + 30 * M), NOW), '还没被智能体读到，将在 24 小时后过期')
    assert.equal(expireHint(exp(6 * H - 1000), NOW), '还没被智能体读到，将在 6 小时后过期')
    assert.equal(expireHint(exp(90 * M), NOW), '还没被智能体读到，将在 2 小时后过期')
    assert.equal(expireHint(exp(62 * M), NOW), '还没被智能体读到，将在 2 小时后过期')
    assert.equal(expireHint(exp(60 * M), NOW), '还没被智能体读到，将在 1 小时后过期')
  })
  it('多出不到 1 分钟的零头不算：慢速时钟 / 两端时钟的小偏差，不能让刚发出的追加在 6 小时保留期下显示成「7 小时」', () => {
    assert.equal(EXPIRE_ROUND_GRACE_MS, 60 * 1000)
    // 卡片的慢速时钟比追加的创建时间还早 30 秒：剩余时间会比保留期多 30 秒
    assert.equal(expireHint(exp(6 * H + 30 * 1000), NOW), '还没被智能体读到，将在 6 小时后过期')
    assert.equal(expireHint(exp(6 * H + 60 * 1000), NOW), '还没被智能体读到，将在 6 小时后过期', '零头正好 1 分钟仍不算')
    assert.equal(expireHint(exp(6 * H + 61 * 1000), NOW), '还没被智能体读到，将在 7 小时后过期', '超过 1 分钟照常向上取整')
    // 时钟偏快的一侧
    assert.equal(expireHint(exp(6 * H - 30 * 1000), NOW), '还没被智能体读到，将在 6 小时后过期')
    // 1 小时多一点：说 1 小时，不说 2 小时
    assert.equal(expireHint(exp(60 * M + 40 * 1000), NOW), '还没被智能体读到，将在 1 小时后过期')
    assert.equal(expireHint(exp(61 * M), NOW), '还没被智能体读到，将在 1 小时后过期')
  })
  it('不到 1 小时改说分钟（向上取整）；已经过点而清理还没来得及标记时说「马上就会过期」', () => {
    assert.equal(expireHint(exp(59 * M), NOW), '还没被智能体读到，将在 59 分钟后过期')
    assert.equal(expireHint(exp(30 * M), NOW), '还没被智能体读到，将在 30 分钟后过期')
    assert.equal(expireHint(exp(1000), NOW), '还没被智能体读到，将在 1 分钟后过期')
    assert.equal(expireHint(exp(0), NOW), '还没被智能体读到，马上就会过期')
    assert.equal(expireHint(exp(-5 * M), NOW), '还没被智能体读到，马上就会过期')
  })
  it('59 分 30 秒向上取整成 60 分钟时，不能说成「60 分钟」而要说「1 小时」', () => {
    assert.equal(expireHint(exp(59 * M + 30 * 1000), NOW), '还没被智能体读到，将在 1 小时后过期')
  })
})

describe('inboxStatus：到期提示与重新排队', () => {
  const H = 3600 * 1000
  const soon = new Date(NOW + 3 * H).toISOString()

  it('排队中、距过期不到 24 小时：带黄色提示；还早或永不过期：没有', () => {
    assert.equal(inboxStatus(item({ expires_at: soon }), NOW).expireHint, '还没被智能体读到，将在 3 小时后过期')
    assert.equal(inboxStatus(item({ expires_at: new Date(NOW + 3 * 24 * H).toISOString() }), NOW).expireHint, '')
    assert.equal(inboxStatus(item(), NOW).expireHint, '')
    assert.equal(inboxStatus(item({ expires_at: null }), NOW).expireHint, '')
  })
  it('已读取（智能体已经读到）与已确认：即使带着到期时间也不提示「还没被读到」', () => {
    assert.equal(inboxStatus(item({ state: 'delivered', delivered_at: at(60), expires_at: soon }), NOW).expireHint, '')
    assert.equal(inboxStatus(item({ state: 'acked', status: 'consumed', expires_at: soon }), NOW).expireHint, '')
  })
  it('排队中的追加没有「重新排队」', () => {
    const s = inboxStatus(item({ expires_at: soon }), NOW)
    assert.equal(s.canRequeue, false)
    assert.equal(s.requeueLabel, '')
  })

  const expired = (over: Partial<QueuedFeedback> = {}) =>
    inboxStatus(item({ state: 'expired', status: 'expired', created_at: at(9 * 86400), ...over }), NOW)

  it('已过期、智能体始终没读到的用户追加：可以重新排队，并说明会发生什么', () => {
    const s = expired()
    assert.equal(s.canRequeue, true)
    assert.equal(s.requeueLabel, '重新排队')
    assert.match(s.requeueTitle, /新的追加/)
    assert.match(s.requeueTitle, /保留期重新计算/)
    assert.match(s.detail, /重新排队/)
    assert.equal(s.expireHint, '')
    assert.equal(s.canRetract, false)
    // 旧行 kind 为空、新行 kind=append 都算用户自己的追加
    assert.equal(expired({ kind: 'append' }).canRequeue, true)
    assert.equal(expired({ kind: undefined }).canRequeue, true)
  })
  it('不能重新排队的过期条目：智能体读到过的、已经重新排过的、不是用户追加的（答复 / 群聊提醒 / 分支消息）', () => {
    const read = expired({ delivered_at: at(2 * 86400) })
    assert.equal(read.canRequeue, false)
    assert.match(read.detail, /读到过这条，但在保留期内一直没有确认/)
    assert.doesNotMatch(read.detail, /一直没有读到/, '读到过的不能说成没读到')
    for (const kind of ['answer', 'chat_mention', 'branch'] as const) {
      assert.equal(expired({ kind }).canRequeue, false, kind)
    }
    const done = expired({ requeued_at: at(60) })
    assert.equal(done.canRequeue, false)
    assert.equal(done.requeueLabel, '重新排队', '按钮文案常量不随可用性变，是否显示看 canRequeue')
    assert.match(done.detail, /已重新排队（1 分钟前）/)
    assert.doesNotMatch(done.detail, /点「重新排队」/)
  })
  it('旧服务端没有 state / expires_at / requeued_at 字段时仍按 status 推导，不出错', () => {
    const s = inboxStatus(item({ status: 'expired' }), NOW)
    assert.equal(s.stage, 'expired')
    assert.equal(s.canRequeue, true)
    assert.equal(s.expireHint, '')
  })
})

describe('保留期设置的文案与校验', () => {
  it('retentionLabel：0 = 永不过期，整天数说「N 天」，其余说「N 小时」', () => {
    assert.equal(retentionLabel(0), '永不过期')
    assert.equal(retentionLabel(1), '1 小时')
    assert.equal(retentionLabel(6), '6 小时')
    assert.equal(retentionLabel(24), '1 天')
    assert.equal(retentionLabel(36), '36 小时')
    assert.equal(retentionLabel(168), '7 天')
    assert.equal(retentionLabel(2160), '90 天')
  })
  it('validRetentionHours：0 或 1 ~ 2160 的整数；小数、负数、越界、字符串、空值都不行；上限可换', () => {
    for (const ok of [0, 1, 24, 168, 2160]) assert.equal(validRetentionHours(ok), true, String(ok))
    for (const bad of [-1, 2161, 1.5, Number.NaN, Infinity, '6', '', null, undefined, true, {}]) {
      assert.equal(validRetentionHours(bad), false, String(bad))
    }
    assert.equal(validRetentionHours(100, 72), false)
    assert.equal(validRetentionHours(72, 72), true)
  })
  it('预设档位：都合法、不重复、从短到长（永不过期放最后），默认 7 天有标注', () => {
    const hours = RETENTION_PRESETS.map(p => p.hours)
    assert.equal(new Set(hours).size, hours.length)
    assert.ok(hours.every(h => validRetentionHours(h)))
    assert.equal(hours[hours.length - 1], 0)
    const finite = hours.slice(0, -1)
    assert.deepEqual([...finite].sort((a, b) => a - b), finite)
    const def = RETENTION_PRESETS.find(p => p.hours === 168)
    assert.ok(def && /默认/.test(def.label))
    assert.equal(RETENTION_PRESETS.filter(p => /默认/.test(p.label)).length, 1)
    assert.ok(RETENTION_PRESETS.every(p => p.label.length > 0))
  })
  it('requeuedToast：说清生成了新的追加、保留期重新计、原记录不变', () => {
    assert.match(requeuedToast(), /新的追加/)
    assert.match(requeuedToast(), /重新计算/)
    assert.match(requeuedToast(), /保持不变/)
  })
})
