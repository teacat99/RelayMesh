// 运行：pnpm --dir frontend run test:unit
// 「主会话页不再显示分支内容」（#285）界面接线的源码级防线：纯函数（branchAttention / branchChipView / attentionEventNeedsRefresh）的行为在 branch.test.ts 里测，
// 这里只确认仓库、会话仓库的实时流与 .vue 组件确实接上了它们（单测不能挂载 Vue 组件，与 branchParams.test.ts 同一做法），防止以后改版时悄悄退回去：
//   · 分支消息流只给「分支自己的页面」取：主会话与没有关系的会话不发请求，主会话页的时间线里没有分支的卡片与事件行；
//   · 分支开始等你回答 / 请示路由给主会话，服务端不发 branch_* 事件：靠会话事件与确认项事件校准页头芯片上的「待答 N」；
//   · 分支页自己的消息流照旧（分支页上看得到与主会话之间的话），分支面板与页头芯片仍在。
// 端到端套件 branch-session / branch-routing 守住真实页面上看到的结果。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

/** 单测是编译到缓存目录里跑的，不能用 import.meta.url 找源码；从当前目录往 frontend/src 找。 */
function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'branchAttention.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

/** 取出 `function name(` / `async function name(` 开头、到下一个顶层 `function` / `async function` / `const x =` 之前的源码。 */
function fnBody(src: string, name: string, indent = ''): string {
  const m = new RegExp(`(?:async )?function ${name}\\(`).exec(src)
  assert.ok(m, `找不到函数 ${name}`)
  const rest = src.slice(m.index + m[0].length)
  const next = new RegExp(`\\n${indent}(?:async )?function \\w+\\(|\\n${indent}const \\w+ = `).exec(rest)
  return rest.slice(0, next ? next.index : rest.length)
}

describe('分支消息流只给分支自己的页面取（#285）', () => {
  const store = read('stores/branches.ts')

  it('切到一个工作流：是分支才取消息流，不是就清空；不再按「在关系里出现过」取（那会给主会话也取）', () => {
    const body = fnBody(store, 'viewWorkflow', '  ')
    assert.match(body, /if \(!asBranch\(workflowId\)\) \{\s*clearFeed\(\)\s*return\s*\}/)
    assert.match(body, /await loadFeed\(workflowId\)/)
    assert.doesNotMatch(body, /involves\(/, '主会话页不取消息流，不能再用 involves 判断')
  })

  it('实时流重取：只有正在看的是分支页才重取它的消息流', () => {
    const body = fnBody(store, 'refreshNow', '  ')
    assert.match(body, /if \(wf && asBranch\(wf\)\) await loadFeed\(wf\)/)
    assert.doesNotMatch(body, /involves\(/)
    assert.match(body, /refreshTick\.value\+\+/, '重取完成仍要递增 refreshTick（分支面板靠它重取参数记录）')
  })

  it('仍对外暴露 itemsFor / titlesFor（分支页的消息流照旧），主会话页拿到的恒为空数组', () => {
    assert.match(store, /\n {4}itemsFor,\n {4}titlesFor,\n/)
    assert.match(fnBody(store, 'itemsFor', '  '), /feedFor\.value === workflowId && feed\.value \? feed\.value\.items : EMPTY_ITEMS/)
  })

  it('时间线只有一处消费消息流：PreviewMessageList 按当前会话取（分支页有内容，其余恒为空）', () => {
    const list = read('components/feedback/preview-view/PreviewMessageList.vue')
    assert.match(list, /branchEntries\(branchStore\.itemsFor\(branchWorkflowId\.value\)\)/)
    assert.match(list, /:titles="branchStore\.titlesFor\(branchWorkflowId\)"/)
    // 别的组件不能另外取消息流，否则主会话页又会冒出分支的内容
    for (const f of ['components/feedback/SessionHeader.vue', 'components/branch/BranchPanel.vue', 'components/sidebar/SidebarItemCard.vue']) {
      if (!existsSync(join(srcDir(), f))) continue
      assert.doesNotMatch(read(f), /branchStore\.(itemsFor|titlesFor|feed)\b/, `${f} 不该读分支消息流`)
    }
  })
})

describe('页头芯片上的「待答 N」靠会话事件与确认项事件校准（#285）', () => {
  it('仓库：onAttentionEvent 用纯函数判断要不要重取，需要才走防抖的 scheduleRefresh；对外暴露', () => {
    const store = read('stores/branches.ts')
    const body = fnBody(store, 'onAttentionEvent', '  ')
    assert.match(body, /if \(!loaded\.value\) return/, '没用到过分支的页面不发请求')
    assert.match(body, /attentionEventNeedsRefresh\(relations\.value, viewedWorkflowId\.value, workflowId\)/)
    assert.match(body, /scheduleRefresh\(\)/)
    assert.match(store, /\n {4}onAttentionEvent,\n/)
    assert.match(store, /import \{[^}]*attentionEventNeedsRefresh[^}]*\} from '\.\.\/lib\/branch'/)
  })

  it('会话仓库：会话事件（保活除外）与确认项事件都会通知分支仓库', () => {
    const session = read('stores/session.ts')
    assert.match(session, /function pokeBranchAttention\(workflowId: string \| undefined \| null\) \{\s*void import\('\.\/branches'\)\.then\(\(\{ useBranchStore \}\) => useBranchStore\(\)\.onAttentionEvent\(workflowId\)\)/)
    // 会话事件：和 Agent 状态校准同一个位置，保活事件不通知（那是每隔几十秒一次的心跳，不是汇报变化）
    const handler = fnBody(session, 'handleSessionEvent', '  ')
    const notKeepalive = /if \(kind !== 'keepalive'\) \{([\s\S]*?)\n {4}\}/.exec(handler)
    assert.ok(notKeepalive, '找不到 handleSessionEvent 里「非保活」的分支')
    assert.match(notKeepalive[1], /pokeBranchAttention\(agentWorkflow\)/)
    // 只带 session_id 的事件：会话取回之后按它自带的工作流补一次
    assert.match(handler, /pokeBranchAttention\(wf\)/)
    // 确认项事件：请示被送出 / 被主会话定夺 / 转交给你
    const confirm = /addEventListener\('confirm_updated'[\s\S]*?\n {4}\}\)/.exec(session)
    assert.ok(confirm, '找不到 confirm_updated 监听')
    assert.match(confirm[0], /pokeBranchAttention\(typeof evt\?\.workflow_id === 'string' \? evt\.workflow_id : undefined\)/)
  })

  it('页头：芯片带上 branchAttention 算出的数；徽标只在主会话芯片上画', () => {
    const header = read('components/feedback/SessionHeader.vue')
    assert.match(header, /import \{ branchAttention, branchChipView \} from '\.\.\/\.\.\/lib\/branch'/)
    assert.match(header, /const branchAttentionView = computed\(\(\) => branchAttention\(sessionWorkflowId\.value \? branchStore\.asMain\(sessionWorkflowId\.value\) : \[\]\)\)/)
    assert.match(header, /branchChipView\(branchOf\.value, activeBranchCount\.value, branchAttentionView\.value\)/)
    const chip = read('components/branch/BranchHeaderChip.vue')
    assert.match(chip, /v-if="chip\.badge"/)
    assert.match(chip, /\{\{ chip\.badge\.text \}\}/)
    // 端到端套件按这两个 data-testid 找元素，改名要两边一起改
    assert.ok(chip.includes('data-testid="session-branch-chip"'))
    assert.ok(chip.includes('data-testid="session-branch-chip-badge"'))
    assert.match(chip, /:data-count="chip\.badge\.count"/)
  })

  it('分支面板：进行中分支的行上写明待主会话定夺的请示数；面板说明不再说「分支的消息出现在这个会话的对话里」', () => {
    const panel = read('components/branch/BranchPanel.vue')
    assert.match(panel, /v-if="b\.status === 'active' && b\.pending_asks"/)
    assert.ok(panel.includes(':data-testid="`branch-panel-asks-${b.branch_workflow_id}`"'))
    assert.ok(!panel.includes('分支里的消息会出现在这个会话的对话里'))
    assert.ok(panel.includes('只出现在分支自己的页面上'))
  })
})
