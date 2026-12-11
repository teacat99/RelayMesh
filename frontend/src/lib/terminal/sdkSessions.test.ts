// 「会话」栏的纯逻辑（#406）：查询状态的说法与轮询规则、刷新按钮能不能点、各个预设「下次接着哪个」、表里每一行的标记与时间、页脚提示。
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { SdkSessionItemView, SdkSessionPresetView, SdkSessionsView } from '@/api/terminal'
import {
  dirChoices,
  lastUsedAt,
  lastUsedText,
  lastUsedTitle,
  presetLine,
  refreshAction,
  sessionBadges,
  sessionName,
  sessionSourceLabel,
  sessionsFooter,
  sessionsNeedPoll,
  sessionsNotice,
  truncatedNote,
} from './sdkSessions'

// ---------- 造数据 ----------

function view(over: Partial<SdkSessionsView> = {}): SdkSessionsView {
  return { state: 'ok', machine_code: 'RM-AAAA-BBBB-CCCC', dir: '/work/app', dirs: ['/work/app'], presets: [], sessions: [], host_listed: true, ...over }
}

function preset(over: Partial<SdkSessionPresetView> = {}): SdkSessionPresetView {
  return { id: 'pin', name: '固定会话', mode: 'resume', ...over }
}

function item(over: Partial<SdkSessionItemView> = {}): SdkSessionItemView {
  return { id: 'agent-1', source: 'host', ...over }
}

const NOW = Date.parse('2026-12-09T10:00:00Z')
const MIN = 60_000

describe('sessionsNeedPoll：查询还在进行才轮询', () => {
  it('loading 与 pending 要轮询', () => {
    assert.equal(sessionsNeedPoll(view({ state: 'loading' })), true)
    assert.equal(sessionsNeedPoll(view({ state: 'pending' })), true)
  })
  it('其余状态（含还没读到）都不轮询', () => {
    for (const s of ['ok', 'idle', 'failed', 'blocked', 'unsupported', 'no_shim', 'shim_old', 'busy', 'no_preset'] as const) {
      assert.equal(sessionsNeedPoll(view({ state: s })), false, s)
    }
    assert.equal(sessionsNeedPoll(null), false)
    assert.equal(sessionsNeedPoll(undefined), false)
  })
})

describe('sessionsNotice：非 ok 状态的提示框', () => {
  it('ok 与还没读到：没有提示框', () => {
    assert.equal(sessionsNotice(view({ state: 'ok' })), null)
    assert.equal(sessionsNotice(null), null)
    assert.equal(sessionsNotice(undefined), null)
  })

  it('每个状态都有标题与语气；服务端的原因与下一步原样带上', () => {
    const cases: Array<[SdkSessionsView['state'], string, string]> = [
      ['idle', 'info', '还没有查询'],
      ['loading', 'info', '正在主机上查询…'],
      ['pending', 'warn', '等待批准'],
      ['failed', 'bad', '没能列出会话'],
      ['blocked', 'warn', '现在查不了'],
      ['unsupported', 'info', '这类主机不支持'],
      ['no_shim', 'warn', '主机上没有垫片'],
      ['shim_old', 'warn', '垫片太旧'],
      ['busy', 'info', '主机正忙'],
      ['no_preset', 'info', '没有 SDK 预设'],
    ]
    for (const [state, tone, title] of cases) {
      const n = sessionsNotice(view({ state, message: '原因 X', next: '下一步 Y' }))
      assert.ok(n, state)
      assert.equal(n.tone, tone, state)
      assert.equal(n.title, title, state)
      assert.equal(n.detail, '原因 X', state)
      assert.equal(n.next, '下一步 Y', state)
    }
  })

  it('只有 loading 在转圈', () => {
    assert.equal(sessionsNotice(view({ state: 'loading' }))?.spinner, true)
    for (const s of ['idle', 'pending', 'failed', 'blocked', 'busy'] as const) {
      assert.equal(sessionsNotice(view({ state: s }))?.spinner, false, s)
    }
  })

  it('失败时带上稳定的错误码；别的状态不带（原因已在文字里）', () => {
    assert.equal(sessionsNotice(view({ state: 'failed', code: 'workspace_missing' }))?.code, 'workspace_missing')
    assert.equal(sessionsNotice(view({ state: 'blocked', code: 'host_offline' }))?.code, '')
    assert.equal(sessionsNotice(view({ state: 'failed' }))?.code, '')
  })

  it('被拒批 / 被取消是人的决定，用提醒的语气，不报红', () => {
    assert.equal(sessionsNotice(view({ state: 'failed', code: 'run_denied' }))?.tone, 'warn')
    assert.equal(sessionsNotice(view({ state: 'failed', code: 'run_cancel' }))?.tone, 'warn')
    assert.equal(sessionsNotice(view({ state: 'failed', code: 'timeout' }))?.tone, 'bad')
  })

  it('Hub 以后加了新状态：照状态名原样显示，不当成错误', () => {
    const n = sessionsNotice(view({ state: 'brand_new' as SdkSessionsView['state'], message: '新说法' }))
    assert.ok(n)
    assert.equal(n.title, 'brand_new')
    assert.equal(n.tone, 'info')
    assert.equal(n.detail, '新说法')
  })

  it('没有原因与下一步时是空串，不是 undefined', () => {
    const n = sessionsNotice(view({ state: 'idle' }))
    assert.ok(n)
    assert.equal(n.detail, '')
    assert.equal(n.next, '')
    assert.equal(n.code, '')
  })
})

describe('refreshAction：刷新按钮', () => {
  it('按钮永远叫「刷新」：「需批准」主机的服务端提示就是「点『刷新』发起一次查询」，不能在 idle 时改名让提示与按钮对不上', () => {
    for (const s of ['idle', 'ok', 'failed', 'blocked', 'loading', 'pending', 'no_shim', 'unsupported'] as const) {
      assert.equal(refreshAction(view({ state: s }), false).label, '刷新', s)
    }
    assert.equal(refreshAction(null, false).label, '刷新')
    assert.equal(refreshAction(view(), true).label, '刷新')
  })

  it('能点：ok / idle / failed / blocked / 缺垫片 / 垫片太旧 / 主机忙 / 还没读到', () => {
    for (const s of ['ok', 'idle', 'failed', 'blocked', 'no_shim', 'shim_old', 'busy'] as const) {
      const a = refreshAction(view({ state: s }), false)
      assert.equal(a.enabled, true, s)
      assert.equal(a.why, '', s)
    }
    assert.equal(refreshAction(null, false).enabled, true)
  })

  it('页面自己有请求在路上：不能点，并说原因', () => {
    const a = refreshAction(view(), true)
    assert.equal(a.enabled, false)
    assert.match(a.why, /正在读取/)
    assert.equal(a.title, a.why)
  })

  it('悬停说明：不能点时就是原因；能点时说这一下会做什么（「需批准」的主机要提醒去批准）', () => {
    for (const s of ['loading', 'pending', 'unsupported', 'no_preset'] as const) {
      const a = refreshAction(view({ state: s }), false)
      assert.equal(a.title, a.why, s)
    }
    assert.match(refreshAction(view({ state: 'idle' }), false).title, /需批准/)
    assert.match(refreshAction(view({ state: 'ok' }), false).title, /10 秒内只认一次/)
    assert.doesNotMatch(refreshAction(view({ state: 'ok' }), false).title, /需批准/)
  })

  it('查询在进行 / 等批准 / 不支持 / 没有预设：不能点，原因各不相同', () => {
    const whys = new Set<string>()
    for (const s of ['loading', 'pending', 'unsupported', 'no_preset'] as const) {
      const a = refreshAction(view({ state: s }), false)
      assert.equal(a.enabled, false, s)
      assert.notEqual(a.why, '', s)
      whys.add(a.why)
    }
    assert.equal(whys.size, 4)
    assert.match(refreshAction(view({ state: 'pending' }), false).why, /批准/)
  })
})

describe('dirChoices：目录候选', () => {
  it('没有或只有一个目录：不需要选', () => {
    assert.deepEqual(dirChoices(null), [])
    assert.deepEqual(dirChoices(undefined), [])
    assert.deepEqual(dirChoices({ dirs: [] }), [])
    assert.deepEqual(dirChoices({ dirs: ['/a'] }), [])
  })
  it('多于一个：全列出来，保持服务端的顺序', () => {
    assert.deepEqual(dirChoices({ dirs: ['/a', '/b', '/c'] }), ['/a', '/b', '/c'])
  })
  it('服务端回了 null（Go 的空切片）也不崩', () => {
    assert.deepEqual(dirChoices({ dirs: null as unknown as string[] }), [])
  })
})

describe('presetLine：各个预设下次怎么接', () => {
  it('指定会话 · 预设里固定的编号', () => {
    const l = presetLine(preset({ conversation_id: 'agent-pinned', pinned: true }), true)
    assert.equal(l.modeLabel, '指定会话')
    assert.equal(l.tone, 'ok')
    assert.equal(l.conv, 'agent-pinned')
    assert.match(l.detail, /agent-pinned/)
    assert.match(l.detail, /预设里固定的编号/)
  })

  it('指定会话 · 没固定编号，接工作流里 SDK 记着的', () => {
    const l = presetLine(preset({ conversation_id: 'agent-remembered' }), true)
    assert.equal(l.tone, 'ok')
    assert.equal(l.conv, 'agent-remembered')
    assert.match(l.detail, /SDK 记着的会话/)
    assert.doesNotMatch(l.detail, /预设里固定/)
  })

  it('指定会话 · 还不知道接哪个：用服务端说的问题，没有就给一句通用的建议；都不是「已就绪」', () => {
    const a = presetLine(preset({ problem: '这个工作流里还没有记着的 SDK 对话' }), true)
    assert.equal(a.tone, 'warn')
    assert.equal(a.conv, '')
    assert.equal(a.detail, '这个工作流里还没有记着的 SDK 对话')
    const b = presetLine(preset(), true)
    assert.equal(b.tone, 'warn')
    assert.match(b.detail, /还不知道要接着哪个会话/)
  })

  it('新会话：下次新开一个，没有要接的编号', () => {
    const l = presetLine(preset({ mode: 'new', name: '新开' }), true)
    assert.equal(l.modeLabel, '新会话')
    assert.equal(l.conv, '')
    assert.equal(l.tone, 'info')
    assert.match(l.detail, /新开一个/)
  })

  it('最近会话：主机列表里有可接的，就说垫片会接哪个', () => {
    const l = presetLine(preset({ mode: 'continue', next_conversation_id: 'agent-new' }), true)
    assert.equal(l.modeLabel, '最近会话')
    assert.equal(l.tone, 'ok')
    assert.equal(l.conv, 'agent-new')
    assert.match(l.detail, /agent-new/)
  })

  it('最近会话：列表拿到了却没有可接的 → 提醒；列表还没拿到 → 只说规则，不下结论', () => {
    const listed = presetLine(preset({ mode: 'continue' }), true)
    assert.equal(listed.tone, 'warn')
    assert.match(listed.detail, /没有没归档的会话/)
    const unknown = presetLine(preset({ mode: 'continue' }), false)
    assert.equal(unknown.tone, 'info')
    assert.match(unknown.detail, /还没拿到主机的列表/)
    assert.equal(unknown.conv, '')
  })

  it('名字为空退回编号；Hub 以后加了新方式：照名字显示，不崩', () => {
    assert.equal(presetLine(preset({ name: '' }), true).name, 'pin')
    const l = presetLine(preset({ mode: 'fork', problem: '新规则' }), true)
    assert.equal(l.modeLabel, 'fork')
    assert.equal(l.detail, '新规则')
    assert.equal(l.tone, 'info')
    assert.equal(presetLine(preset({ mode: '' }), true).modeLabel, '未知')
  })
})

describe('sessionBadges：一行上的标记', () => {
  it('什么标记都没有', () => {
    assert.deepEqual(sessionBadges(item()), [])
  })

  it('三种标记各有标题与悬停解释，顺序固定：工作流记着的、已归档、主机上找不到', () => {
    const bs = sessionBadges(item({ remembered: true, archived: true, missing: true }))
    assert.deepEqual(
      bs.map(b => b.key),
      ['remembered', 'archived', 'missing']
    )
    assert.deepEqual(
      bs.map(b => b.tone),
      ['ok', 'info', 'warn']
    )
    for (const b of bs) {
      assert.notEqual(b.label, '')
      assert.notEqual(b.title, '')
    }
  })

  it('单个标记', () => {
    assert.deepEqual(sessionBadges(item({ archived: true })).map(b => b.label), ['已归档'])
    assert.deepEqual(sessionBadges(item({ missing: true })).map(b => b.label), ['主机上找不到'])
    assert.deepEqual(sessionBadges(item({ remembered: true })).map(b => b.label), ['工作流记着的'])
  })
})

describe('sessionSourceLabel', () => {
  it('主机 / Hub 记录 / 两边都有；没有或未知照原样', () => {
    assert.equal(sessionSourceLabel('host'), '主机')
    assert.equal(sessionSourceLabel('hub'), 'Hub 记录')
    assert.equal(sessionSourceLabel('both'), '主机 + Hub')
    assert.equal(sessionSourceLabel('elsewhere'), 'elsewhere')
    assert.equal(sessionSourceLabel(''), '—')
    assert.equal(sessionSourceLabel(undefined), '—')
  })
})

describe('最近使用：主机报的与 Hub 用过的取较晚者', () => {
  const host = '2026-12-09T09:00:00Z'
  const hub = '2026-12-09T09:30:00Z'

  it('lastUsedAt', () => {
    assert.equal(lastUsedAt({ last_modified: host, hub_used_at: hub }), hub)
    assert.equal(lastUsedAt({ last_modified: hub, hub_used_at: host }), hub)
    assert.equal(lastUsedAt({ last_modified: host }), host)
    assert.equal(lastUsedAt({ hub_used_at: hub }), hub)
    assert.equal(lastUsedAt({}), '')
  })

  it('两个时间相同取主机报的；读不懂的时间当作没有', () => {
    assert.equal(lastUsedAt({ last_modified: host, hub_used_at: host }), host)
    assert.equal(lastUsedAt({ last_modified: 'not a time', hub_used_at: hub }), hub)
    assert.equal(lastUsedAt({ last_modified: host, hub_used_at: 'nope' }), host)
    assert.equal(lastUsedAt({ last_modified: 'x', hub_used_at: 'y' }), '')
  })

  it('lastUsedText：几分钟前；没有时间是「—」', () => {
    const t = new Date(NOW - 5 * MIN).toISOString()
    assert.equal(lastUsedText({ last_modified: t }, NOW), '5 分钟前')
    assert.equal(lastUsedText({ hub_used_at: t }, NOW), '5 分钟前')
    assert.equal(lastUsedText({}, NOW), '—')
  })

  it('lastUsedText 取较晚者', () => {
    const early = new Date(NOW - 3 * 60 * MIN).toISOString()
    const late = new Date(NOW - 2 * MIN).toISOString()
    assert.equal(lastUsedText({ last_modified: early, hub_used_at: late }, NOW), '2 分钟前')
  })

  it('lastUsedTitle：各写各的时间；没有的不写', () => {
    const all = lastUsedTitle({ last_modified: host, hub_used_at: hub, created_at: '2026-12-01T00:00:00Z' }).split('\n')
    assert.equal(all.length, 3)
    assert.match(all[0], /^主机上最近使用：/)
    assert.match(all[1], /^Hub 最近一次用它运行：/)
    assert.match(all[2], /^创建于：/)
    // 绝对时间按中文习惯写成「年/月/日 时:分:秒」（24 小时制）；具体哪一天、几点随浏览器所在时区，格式不随。
    for (const line of all) assert.match(line, /：\d{4}\/\d{1,2}\/\d{1,2} \d{2}:\d{2}:\d{2}$/)
    assert.equal(lastUsedTitle({ hub_used_at: hub }).split('\n').length, 1)
    assert.match(lastUsedTitle({ hub_used_at: hub }), /^Hub 最近一次用它运行：/)
    assert.equal(lastUsedTitle({}), '')
    assert.equal(lastUsedTitle({ last_modified: 'garbage' }), '')
  })
})

describe('sessionName', () => {
  it('主机给的名字（去掉首尾空白）；没有就是「未命名」', () => {
    assert.equal(sessionName({ name: '  重构登录  ' }), '重构登录')
    assert.equal(sessionName({ name: '' }), '（未命名）')
    assert.equal(sessionName({ name: '   ' }), '（未命名）')
    assert.equal(sessionName({}), '（未命名）')
  })
})

describe('truncatedNote', () => {
  it('只有主机上的会话比列出来的多时才有，并说清为什么不标「主机上找不到」', () => {
    assert.equal(truncatedNote(view()), '')
    assert.equal(truncatedNote(view({ truncated: false })), '')
    assert.equal(truncatedNote(null), '')
    assert.equal(truncatedNote(undefined), '')
    const n = truncatedNote(view({ truncated: true }))
    assert.match(n, /比这里列出的多/)
    assert.match(n, /不标「主机上找不到」/)
  })
})

describe('sessionsFooter', () => {
  it('没有数据没有页脚', () => {
    assert.deepEqual(sessionsFooter(null, NOW), [])
    assert.deepEqual(sessionsFooter(undefined, NOW), [])
    assert.deepEqual(sessionsFooter(view(), NOW), [])
  })

  it('取得时间', () => {
    const f = sessionsFooter(view({ checked_at: new Date(NOW - 3 * MIN).toISOString() }), NOW)
    assert.deepEqual(f, ['主机列表取得于 3 分钟前'])
  })

  it('缓存的结果提示一句；手动刷新被节流时换成节流的说法，不重复说缓存', () => {
    const at = new Date(NOW - MIN).toISOString()
    const cached = sessionsFooter(view({ checked_at: at, cached: true }), NOW)
    assert.equal(cached.length, 2)
    assert.match(cached[1], /缓存/)
    const throttled = sessionsFooter(view({ checked_at: at, cached: true, throttled: true }), NOW)
    assert.equal(throttled.length, 2)
    assert.match(throttled[1], /10 秒内只查一次/)
    assert.doesNotMatch(throttled.join('\n'), /缓存的结果/)
  })

  it('失败结论也有取得时间（它被缓存过）', () => {
    const f = sessionsFooter(view({ state: 'failed', checked_at: new Date(NOW - 20 * 1000).toISOString() }), NOW)
    assert.deepEqual(f, ['主机列表取得于 20 秒前'])
  })
})
