// 「重点」通知（#275）的接线检查：纯函数在 keyNotice.test.ts / slideConfirm.test.ts 里测了，
// 这里守住组件与 store 里「把它们接起来」的那几处——这些地方一旦被改坏（事件名对不上、滑块跑到正文门外、
// 条目键与摘要条的跳转目标不一致……）单靠类型检查发现不了，页面上只会表现为「徽标不更新」「点了没反应」。
// 单测是编译到缓存目录里跑的，只能按源码文本检查；真实的交互由 e2e（key-notice 套件）覆盖。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import { keyNoticeEntryKey } from './keyNotice'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'keyNoticeWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

describe('重点通知（#275）接线：store 与接口', () => {
  const store = read('stores/session.ts')

  it('接口：确认走 POST /sessions/:id/ack，会话编号要编码', () => {
    assert.match(read('api/client.ts'), /async ack\(id: string\)[^\n]*\{\s*\n\s*const res = await api\.post\(`\/sessions\/\$\{encodeURIComponent\(id\)\}\/ack`\)/)
  })

  it('store：待确认条数单独存（不挂在会话行上），随会话列表 / 当前会话一起并入，并对外暴露', () => {
    assert.match(store, /const keyNoticeCounts = ref<KeyNoticeCounts>\(\{\}\)/)
    // 并入口与工作流聚合是同一个函数：列表与当前会话两条取数路径都经过它，不用各写一遍
    assert.match(store, /function absorbWorkflowAggregates[\s\S]{0,600}mergeKeyNoticeCounts\(keyNoticeCounts\.value, rows, requestStartedAt\)/)
    assert.match(store, /return \{[\s\S]*\n\s+keyNoticeCounts,\n\s+ackKeyNotice,/)
  })

  it('store：key_notice_updated 事件直接校准侧栏徽标（事件名与后端 onUpdate 一致）', () => {
    assert.match(store, /addEventListener\('key_notice_updated'[\s\S]{0,500}patchKeyNoticeCount\(keyNoticeCounts\.value, evt\.workflow_id, evt\.unacked_key_notices, Date\.now\(\)\)/)
    // 后端两处发布（智能体发布 / 网页确认）发的就是这个名字与这两个字段
    const repo = join(srcDir(), '..', '..')
    const mcp = readFileSync(join(repo, 'internal', 'mcp', 'async_mode.go'), 'utf8')
    assert.match(mcp, /onUpdate\("key_notice_updated", map\[string\]any\{\s*"workflow_id":[\s\S]{0,80}"unacked_key_notices":/)
    const api = readFileSync(join(repo, 'internal', 'api', 'key_notices.go'), 'utf8')
    assert.match(api, /h\.broker\.Broadcast\("key_notice_updated", gin\.H\{\s*"workflow_id":[\s\S]{0,80}"unacked_key_notices":/)
  })

  it('store：确认动作不做乐观更新——先等接口成功，再把返回的会话补丁进缓存并校准计数；失败原样抛出', () => {
    const fn = store.match(/async function ackKeyNotice\(sessionId: string\) \{[\s\S]*?\n  \}\n/)
    assert.ok(fn, '找不到 ackKeyNotice')
    assert.match(fn[0], /const res = await sessionsApi\.ack\(sessionId\)/)
    assert.match(fn[0], /applySessionPayload\(res\.session\)/)
    assert.match(fn[0], /patchKeyNoticeCount\(keyNoticeCounts\.value, wf, res\.session\.unacked_key_notices, Date\.now\(\)\)/)
    assert.doesNotMatch(fn[0], /catch/, '失败要抛给滑块去复位，不在 store 里吞掉')
  })
})

describe('重点通知（#275）接线：滑块组件', () => {
  const slide = read('components/feedback/preview-view/SlideToConfirm.vue')

  it('判断全交给 lib/slideConfirm（有单测），组件只接指针与键盘事件', () => {
    assert.match(slide, /from '\.\.\/\.\.\/\.\.\/lib\/slideConfirm'/)
    assert.match(slide, /slideReached\(offset\.value, max\.value\)/)
    assert.match(slide, /slideKeyAction\(e\.key\)/)
    assert.match(slide, /slideMaxOffset\(t\.clientWidth, h\.offsetWidth, TRACK_PAD\)/)
  })

  it('指针：捕获 + 取消 + 竖向手势留给页面滚动；松手没到位弹回，被系统打断也弹回', () => {
    assert.match(slide, /setPointerCapture/)
    assert.match(slide, /@pointercancel="finishDrag\(\$event, true\)"/)
    assert.match(slide, /@pointerup="finishDrag\(\$event, false\)"/)
    assert.match(slide, /touch-pan-y/)
    assert.match(slide, /if \(!cancelled && slideReached\(offset\.value, max\.value\)\) complete\(\)\s*\n\s*else offset\.value = 0/)
    // 鼠标只认左键
    assert.match(slide, /e\.pointerType === 'mouse' && e\.button !== 0/)
  })

  it('可访问性：role=slider + aria 值 + 键盘确认；提示文字的 id 每个实例各用各的', () => {
    assert.match(slide, /role="slider"/)
    assert.match(slide, /tabindex="0"/)
    assert.match(slide, /:aria-valuenow="Math\.round\(progress \* 100\)"/)
    assert.match(slide, /@keydown="onKeydown"/)
    assert.match(slide, /const hintId = useId\(\)/)
    assert.match(slide, /:aria-describedby="hintId"/)
    assert.match(slide, /<span :id="hintId" class="sr-only">/)
    assert.doesNotMatch(slide, /\bid="key-notice-slide-hint"/, '同一页会有多张重点通知卡，写死的 id 会重复')
  })

  it('偏好减少动画时没有回弹与转圈动画；触屏上滑块与轨道更大', () => {
    assert.match(slide, /motion-reduce:transition-none/)
    assert.match(slide, /motion-reduce:animate-none/)
    assert.match(slide, /pointer-coarse:size-11/)
    assert.match(slide, /pointer-coarse:h-\[50px\]/)
  })

  it('形状（用户 #2595）：滑块是方块，轨道与已滑过的部分是小圆角矩形，不再是圆形 / 胶囊；轨道高度算上边框，滑块上下居中', () => {
    // 圆形 / 胶囊（rounded-full）在这个组件里一处都不该有
    assert.doesNotMatch(slide, /rounded-full/, '滑块、轨道、已滑过的部分都不该是圆形 / 胶囊')
    // 滑块：正方形（size-9，触屏 size-11）+ 比轨道小一圈的圆角
    assert.match(slide, /class="absolute left-0\.5 top-0\.5 z-20 grid size-9 [^"]*\brounded-sm\b[^"]*pointer-coarse:size-11"/)
    // 轨道与「已滑过的部分」：同系的小圆角矩形
    assert.match(slide, /class="relative flex h-\[42px\] [^"]*\brounded-md\b[^"]*pointer-coarse:h-\[50px\]"/)
    assert.match(slide, /class="pointer-events-none absolute inset-y-0 left-0 rounded-md /)
    // 轨道高度 = 滑块 36 + 上下各留 2 + 上下边框各 1 = 42（触屏 44 + 4 + 2 = 50）；留的空与 left-0.5 / top-0.5 是同一个数
    assert.match(slide, /const TRACK_PAD = 2\b/)
    assert.doesNotMatch(slide, /\bh-10\b|\bh-12\b/, '轨道高度要算上边框：旧的 h-10 / h-12 会让滑块贴在轨道下沿上')
  })

  it('失败复位：父组件传来 error 就回到起点，可以再滑', () => {
    assert.match(slide, /watch\(\(\) => props\.error, v => \{\s*\n\s*if \(v\) reset\(\)/)
  })
})

describe('重点通知（#275）接线：卡片、摘要条与侧栏徽标', () => {
  const card = read('components/feedback/preview-view/PreviewNoticeCard.vue')
  const base = read('components/feedback/preview-view/PreviewMessageCard.vue')
  const list = read('components/feedback/preview-view/PreviewMessageList.vue')
  const sidebar = read('components/sidebar/SidebarItemCard.vue')

  it('通知卡：待确认 = 重点且没有确认时间；待确认时琥珀强调卡，确认后恢复普通样子', () => {
    assert.match(card, /const pending = computed\(\(\) => isKeyNotice\(session\.value\) && !session\.value\.acked_at\)/)
    assert.match(card, /:tone="pending \? 'amber' : undefined"/)
    assert.match(card, /:emphasized="pending"/)
    assert.match(card, /data-testid="key-notice-badge"/)
    assert.match(card, /data-testid="key-notice-acked"/)
    assert.match(card, /:data-key-notice="pending \? 'unacked' : acked \? 'acked' : undefined"/)
  })

  it('通知卡：已确认标签按「智能体是否已知晓（ack_told_at）」单勾 / 双勾，宽屏才接「智能体已知晓」，悬停说明随之变化（#377）', () => {
    assert.match(card, /const agentTold = computed\(\(\) => isAgentToldKeyNotice\(session\.value\)\)/)
    assert.match(card, /:data-agent-told="agentTold \? 'true' : 'false'"/)
    assert.match(card, /<CheckCheck v-if="agentTold"[^>]*data-testid="key-notice-told-icon"/)
    assert.match(card, /<Check v-else class="size-3"/)
    assert.match(card, /<span v-if="agentTold" class="hidden sm:inline" data-testid="key-notice-told">\{\{ keyNoticeToldSuffix\(\) \}\}<\/span>/)
    assert.match(card, /:title="keyNoticeAckedTitle\(session\.acked_at, session\.ack_told_at\)"/)
  })

  it('通知卡：滑块放在正文门里面（正文还没取回时不出现，避免没看内容就确认），滑到位调 store 的确认', () => {
    assert.match(card, /<PreviewBodyGate :session="session">[\s\S]*<SlideToConfirm v-if="pending"[\s\S]*<\/PreviewBodyGate>/)
    assert.match(card, /@confirm="onAck"/)
    assert.match(card, /await sessionStore\.ackKeyNotice\(session\.value\.session_id\)/)
    // 失败给滑块一段说明文字，成功时不动 error（卡片会被换成已确认）
    assert.match(card, /ackError\.value = ackErrorText\(err\)/)
  })

  it('统一消息卡：强调是整串替换而不是叠加（两个底色类同时在，谁生效取决于样式表顺序），只对智能体一侧生效', () => {
    assert.match(base, /props\.emphasized \? EMPHASIZED_CLASS : AGENT_CLASS/)
    assert.match(base, /if \(meta\.value\.sender === 'user'\) return USER_CLASS/)
    assert.match(base, /:data-card-emphasized="emphasized && meta\.sender !== 'user' \? 'true' : undefined"/)
    assert.match(base, /CARD_TONE_CLASS\[props\.tone \?\? meta\.value\.tone\]/)
  })

  it('摘要条：数据源是整张表里的通知，跳转目标的条目键与时间线拼条目时用的键一致', () => {
    assert.match(list, /const pendingKeyNotices = computed\(\(\) => unackedKeyNotices\(props\.notices\)\)/)
    assert.match(list, /scrollToEntry\(keyNoticeEntryKey\(first\.session_id\)\)/)
    assert.match(list, /data-testid="key-notice-bar"/)
    assert.match(list, /data-testid="key-notice-bar-jump"/)
    // 时间线拼通知条目的键必须就是 keyNoticeEntryKey 的格式，否则「跳到最早一条」找不到卡
    assert.match(list, /entries\.push\(\{ kind: 'notice', key: `notice-\$\{n\.session_id\}`/)
    assert.equal(keyNoticeEntryKey('sess-abc'), 'notice-sess-abc')
  })

  it('摘要条：加载中（骨架）不显示；清零后消失', () => {
    assert.match(list, /v-if="!props\.loading && pendingKeyNotices\.length > 0"/)
  })

  it('侧栏徽标：只给汇报会话画，数量取自 store 的计数表，用 stableComputed 避免每次事件都整张卡重画', () => {
    assert.match(sidebar, /const keyNoticeCount = stableComputed\(\(\) =>\s*\n\s*props\.item\.type === 'feedback' \? keyNoticeCountOf\(sessionStore\.keyNoticeCounts, props\.item\.workflow_id\) : 0,/)
    assert.match(sidebar, /v-if="keyNoticeCount > 0"/)
    assert.match(sidebar, /data-testid="sidebar-key-notice"/)
  })
})
