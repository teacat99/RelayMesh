// 运行：pnpm --dir frontend run test:unit
// 守护「页脚快捷条里的芯片不因为文字变化而抖」（#197）。
// 背景：快捷条是一行靠左排的 flex，前面某个芯片的宽度变了，后面所有芯片都会被推着走（窄屏是横滑条，宽屏还可能换行）。
// 在真实会话里量到两处最频繁的来源：Agent 子活动文字（几秒换一次，宽度差最多十几 em）与收件箱芯片的「hook N 秒前」。
// #375 起收件箱芯片并进了首个状态条，图标旁的时间改成紧凑写法（3s / 5m / 3h / 99d，最多 3 个字符），预留的是 3ch。
// 做法：收件箱段的随时间变的文字预留固定宽度；Agent 子活动文字当时也预留了（固定 10em 的盒子），但那个盒子带来芯片里的空白
// （#222 / #833），用户确认项 Q74 选 b：宁可后面的芯片随文字挪动，也不要空白——所以子活动现在宽度完全跟着文字走，这里守住「不再预留」。
// 其余芯片的文字按现在的格式宽度本来就不变，这里用断言把「为什么不用预留」钉住，以后谁改了格式让宽度开始变，测试会提醒他补预留。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import type { InboxConfig, InboxConfigView } from '../api/types'
import { subText } from './agentState'
import { INBOX_SEGMENT_TIME_MIN_CH, inboxChipTextIsTimed, inboxChipView, inboxSegmentView, type InboxChipView, type InboxSegmentView } from './inbox'
import { wrapupChip } from './wrapupGate'

/** 单测是编译到缓存目录里跑的，不能用 import.meta.url 找源码；从当前目录往 frontend/src 找。 */
function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'chipWidth.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

/** 等宽字体里的估算宽度（单位 em）：ASCII 约 0.6em，汉字等全角约 1em。 */
function widthEm(text: string): number {
  let w = 0
  for (const ch of text) w += (ch.codePointAt(0) ?? 0) < 0x80 ? 0.6 : 1
  return w
}

const NOW = Date.parse('2026-10-09T12:00:00Z')
const at = (secondsAgo: number) => new Date(NOW - secondsAgo * 1000).toISOString()
const allOn: InboxConfig = { enabled: true, receipt_hint: true, hooks: true, prompt_clause: true }
const cfgView = (over: Partial<InboxConfig> = {}, envOff = false): InboxConfigView => {
  const saved = { ...allOn, ...over }
  return { ...saved, env_off: envOff, effective: envOff ? { ...saved, enabled: false } : saved }
}
const chip = (over: { cfg?: InboxConfigView; hookSeenAt?: string | null }): InboxChipView =>
  inboxChipView({ cfg: over.cfg ?? cfgView(), hookSeenAt: over.hookSeenAt ?? null, activityAt: null, items: [], nowMs: NOW })!
const segment = (over: { cfg?: InboxConfigView; hookSeenAt?: string | null }): InboxSegmentView =>
  inboxSegmentView({ cfg: over.cfg ?? cfgView(), hookSeenAt: over.hookSeenAt ?? null, activityAt: null, items: [], nowMs: NOW })!

/** 「hook 来问过」的各种新鲜度：刚刚、秒、分钟、小时、天的边界与最宽的写法。 */
const AGES_SEC = [0, 3, 5, 9, 10, 59, 60, 61, 599, 600, 3599, 3600, 47 * 3600, 47 * 3600 + 3599, 48 * 3600, 99 * 86400, 100 * 86400]
const TIMED_TEXT = /^hook (刚刚|\d+ (秒|分钟|小时|天)前)$/

describe('收件箱段（并入首个状态条，#375）：随时间变的时间预留固定宽度', () => {
  it('inboxChipTextIsTimed 只对「hook 来问过」的三档为真', () => {
    assert.equal(inboxChipTextIsTimed('active'), true)
    assert.equal(inboxChipTextIsTimed('recent'), true)
    assert.equal(inboxChipTextIsTimed('idle'), true)
    assert.equal(inboxChipTextIsTimed('none'), false)
    assert.equal(inboxChipTextIsTimed('muted'), false)
    assert.equal(inboxChipTextIsTimed('off'), false)
  })

  it('「hook 刚刚 / N 秒前 / N 分钟前 / N 小时前 / N 天前」都是 timed，其余几种文字都不是', () => {
    for (const s of AGES_SEC) {
      const v = chip({ hookSeenAt: at(s) })
      assert.match(v.text, TIMED_TEXT, `${s} 秒前：${v.text}`)
      assert.equal(inboxChipTextIsTimed(v.level), true, `${s} 秒前应预留宽度（level=${v.level}）`)
    }
    const others: Array<[string, InboxChipView]> = [
      ['hook 层开着从没来过', chip({ hookSeenAt: null })],
      ['hook 层关了且来过（已静音）', chip({ cfg: cfgView({ hooks: false }), hookSeenAt: at(30) })],
      ['hook 层关了且没来过', chip({ cfg: cfgView({ hooks: false }), hookSeenAt: null })],
      ['提醒总开关关了', chip({ cfg: cfgView({ enabled: false }), hookSeenAt: at(30) })],
      ['环境变量关了提醒', chip({ cfg: cfgView({}, true), hookSeenAt: at(30) })],
    ]
    for (const [name, v] of others) {
      assert.doesNotMatch(v.text, TIMED_TEXT, `${name}：${v.text}`)
      assert.equal(inboxChipTextIsTimed(v.level), false, `${name} 不该预留宽度（level=${v.level}）`)
    }
  })

  it('状态条上的时间是紧凑写法（#375）：每一档都是「一到两位数字 + 一个字母」，宽度不超过预留的 3ch', () => {
    // 状态条是 font-mono：每个字符都是 1ch，所以预留 3ch 恰好装下最宽的写法（99d / 59m / 23h / 59s），也不浪费
    const widths = AGES_SEC.map(s => segment({ hookSeenAt: at(s) }).time.length)
    const widest = Math.max(...widths)
    assert.ok(widest <= INBOX_SEGMENT_TIME_MIN_CH, `最宽 ${widest}ch 超过预留的 ${INBOX_SEGMENT_TIME_MIN_CH}ch`)
    assert.equal(widest, INBOX_SEGMENT_TIME_MIN_CH, '预留比最宽的写法还宽（浪费）')
    for (const s of AGES_SEC) assert.match(segment({ hookSeenAt: at(s) }).time, /^\d{1,2}[smhd]$/, `${s} 秒前`)
    // 100 天以上也封顶在 99d，宽度不会再变
    assert.equal(segment({ hookSeenAt: at(100 * 86400) }).time, '99d')
    assert.equal(segment({ hookSeenAt: at(5000 * 86400) }).time, '99d')
  })

  it('模板里用的是字面量类名 min-w-[3ch]，与常量一致，并且只在 timed 时加（Tailwind 只认源码里完整出现的类名）', () => {
    const vue = read('components/feedback/AgentStatusChip.vue')
    assert.match(vue, new RegExp(`min-w-\\[${INBOX_SEGMENT_TIME_MIN_CH}ch\\]`), '模板里没有与常量一致的 min-w 类名')
    const block = vue.slice(vue.indexOf('data-testid="inbox-chip-time"') - 200, vue.indexOf('data-testid="inbox-chip-time"') + 400)
    assert.ok(/:class="inboxTimeTimed \? 'min-w-\[\d+ch\]' : ''"/.test(block), '写法应是条件类名：timed 才加，其余留空')
    assert.ok(vue.includes('inboxChipTextIsTimed(inbox.value.level)'), 'timed 必须由 inboxChipTextIsTimed 决定')
  })

  it('时间文字必须靠左并用等宽数字：不写 text-left 会继承 <button> 默认的居中，盒子两边各空一截（#222 / #833）', () => {
    const vue = read('components/feedback/AgentStatusChip.vue')
    const at0 = vue.indexOf('data-testid="inbox-chip-time"')
    assert.ok(at0 > 0, '找不到收件箱时间的 span')
    const m = vue.slice(at0, at0 + 300).match(/class="([^"]*)"/)
    assert.ok(m, '找不到收件箱时间的 class')
    const classes = m![1]!.split(/\s+/)
    assert.ok(classes.includes('text-left'), `收件箱时间缺少 text-left（现有：${classes.join(' ')}）`)
    assert.ok(classes.includes('tabular-nums'), `收件箱时间缺少 tabular-nums（现有：${classes.join(' ')}）`)
  })

  it('原来独立的 hook 状态条已并入首个状态条：组件文件与输入区里的用法都不在了，收件箱段与浮层小节在 AgentStatusChip 里', () => {
    assert.ok(!existsSync(join(srcDir(), 'components/feedback/InboxStatusChip.vue')), '独立的 InboxStatusChip 应已删除')
    assert.ok(!read('components/feedback/FeedbackInputDock.vue').includes('InboxStatusChip'), '输入区里不该再有 InboxStatusChip')
    const vue = read('components/feedback/AgentStatusChip.vue')
    assert.ok(vue.includes('data-testid="inbox-chip"'), '收件箱段在首个状态条里')
    assert.ok(vue.includes('<InboxPanel'), '浮层里接着收件箱一节')
    assert.ok(existsSync(join(srcDir(), 'components/feedback/InboxPanel.vue')))
  })

  it('#246 的占位：只在有 Agent 会话时才记住芯片的整体宽度（没有会话时画的是只有收件箱段的小芯片，被记住的话，空会话下次放行前会多出一块空位）', () => {
    const vue = read('components/feedback/AgentStatusChip.vue')
    const at0 = vue.indexOf('rememberTimer = setTimeout(')
    assert.ok(at0 > 0, '找不到记住宽度的定时器')
    const body = vue.slice(at0, at0 + 900)
    const guard = body.indexOf('if (!session.value) return')
    const patch = body.indexOf('patchShellHint(')
    assert.ok(guard > 0, '记住宽度之前必须先判断有没有 Agent 会话（#375 的 shell-shift 回归：只有收件箱段的小芯片被记成了占位）')
    assert.ok(patch > guard, '这个判断必须在 patchShellHint 之前')
  })
})

describe('Agent 状态芯片：子活动文字的宽度完全跟着文字走（Q74 选 b，取代 #197 的固定 10em 盒子）', () => {
  it('子活动文字的宽度差确实很大：它换文字时芯片宽度会跟着变——这是用户选定的取舍（宁可后面的芯片挪动，也不要空白）', () => {
    const widths = ['thinking', 'tool:Shell', 'tool:StrReplace'].map(s => widthEm(subText(s)))
    assert.ok(Math.max(...widths) - Math.min(...widths) > 4, `宽度差 ${Math.max(...widths) - Math.min(...widths)}em`)
  })

  it('子活动文字本身有长度上限（工具名被截短），英文工具名再长也放得进芯片的最大宽度（sm:max-w-[30rem]，12px 字号下 = 40em）', () => {
    const longest = subText('tool:' + 'X'.repeat(200))
    assert.ok(widthEm(longest) <= 40 - 12, `最长的子活动「${longest}」约 ${widthEm(longest)}em，要给前面的圆点 / 状态词 / 后面的用时留出至少 12em`)
    // 芯片的最大宽度写在模板里：这条保证上面的 40em 没有悄悄变
    assert.ok(/sm:max-w-\[30rem\]/.test(read('components/feedback/AgentStatusChip.vue')), '芯片的最大宽度变了，同步改上面的 40em')
  })

  it('模板：不预留固定宽度、不禁止收缩（空白会让芯片里出现一截一截的空）；写不下才截断；窄屏仍然不显示', () => {
    const vue = read('components/feedback/AgentStatusChip.vue')
    const m = vue.match(/<span data-testid="agent-status-detail" class="([^"]*)"/)
    assert.ok(m, '找不到子活动文字的 span')
    const classes = m![1]!.split(/\s+/)
    for (const c of ['truncate', 'hidden', 'sm:block']) {
      assert.ok(classes.includes(c), `子活动文字缺少类名 ${c}（现有：${classes.join(' ')}）`)
    }
    assert.ok(!classes.some(c => /^(sm:)?w-\[/.test(c) || /^(sm:)?min-w-(?!0$)/.test(c)), `不能再给子活动预留固定宽度（现有：${classes.join(' ')}）`)
    assert.ok(!classes.includes('shrink-0'), '不能禁止收缩：写不下的长文字要截断，而不是把芯片撑出屏幕')
    assert.ok(!classes.some(c => /^(sm:)?inline$/.test(c)), '行内元素上 truncate 不生效，必须是块级')
  })
})

describe('收尾芯片的文字没有随时间变化的部分（不需要预留宽度，改格式时由这里提醒）', () => {
  it('收尾芯片：文字只在任务 / 收件箱 / 放行事件发生时才变，没有倒计时', () => {
    const w = (over: Record<string, unknown>) => wrapupChip({ strict_wrapup: true, wrapup: { state: 'blocked', line: '', ...over } as never })!
    const texts = [
      w({ state: 'ready' }).text,
      w({ state: 'released', waived: 12 }).text,
      ...[1, 9, 10, 99].map(n => w({ pending: n }).text),
      ...[1, 9, 10, 99].map(n => w({ pending: 0, unread: n }).text),
    ]
    for (const t of texts) assert.doesNotMatch(t, /\d:\d\d|倒计时/, `文字里不该有倒计时：${t}`)
    // 个数最多两位时芯片文字不超过「未完成 99」这个宽度（等宽字体里估算）
    for (const t of texts) assert.ok(widthEm(t) <= widthEm('未完成 99'), `${t} 比「未完成 99」还宽`)
  })
})
