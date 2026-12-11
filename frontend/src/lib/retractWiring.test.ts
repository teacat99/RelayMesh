// 运行：pnpm --dir frontend run test:unit
// 撤回待确认（#382）的接线守卫：规则本身在 retractPending.test.ts / retractFlow.test.ts 里用假存储、假请求测过；
// 这里只守住「会话页的两种撤回真的走了这套流程」，防止有人改回「await 请求、成功才放回输入框、失败只弹一句撤回失败」的旧写法。
// 行为（撤回成功但响应丢了 → 内容自动放回输入框）靠 e2e 守住（scripts/e2e-terminal/e2e/retract-pending.mjs）。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'retractWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

/** 取出 `function name(...) {` 到与它配对的右花括号之间的函数体。 */
function bodyOf(src: string, signature: RegExp): string {
  const m = signature.exec(src)
  assert.ok(m, `找不到 ${signature}`)
  const open = src.indexOf('{', m.index + m[0].length - 1)
  let depth = 0
  for (let i = open; i < src.length; i++) {
    if (src[i] === '{') depth++
    else if (src[i] === '}' && --depth === 0) return src.slice(open + 1, i)
  }
  throw new Error(`${signature} 的花括号没有配对`)
}

describe('会话页的撤回走「撤回待确认」流程（#382）', () => {
  const view = read('views/FeedbackView.vue')

  it('两个撤回处理函数都通过 runRetract：不再裸 await 仓库的撤回、不再直接往输入区塞内容', () => {
    for (const [name, kind] of [
      ['handleRevokeSession', 'session'],
      ['handleRevokeQueued', 'queued'],
    ] as const) {
      const body = bodyOf(view, new RegExp(`async function ${name}\\([^\\n]*\\) \\{$`, 'm'))
      assert.match(body, /await runRetract\(/, `${name} 要走 runRetract`)
      assert.match(body, new RegExp(`kind: '${kind}'`))
      assert.doesNotMatch(body, /await\s+sessionStore\.(revokeFeedback|revokeQueuedFeedback)\(/, `${name} 里裸 await 撤回，失败时没人对账`)
      assert.doesNotMatch(body, /loadSpecificContent\(/, `${name} 里直接塞输入区，要走 restoreIntoDock（只放进它所属的工作流）`)
      assert.match(body, /restoreIntoDock,?\s*\)/, `${name} 要用 restoreIntoDock 放回`)
      assert.match(body, /reportRetract\(report, true\)/)
      assert.match(body, /if \(report\.outcome\.status === 'pending'\) scheduleRetractTimer\(\)/, `${name} 没拿到答复时要排对账定时器`)
    }
  })

  it('请求由仓库的撤回动作发（它们会顺手把本地列表 / 会话状态对上）；会话的对账查状态用 GET', () => {
    const apis = bodyOf(view, /const retractApis: RetractApis = \{$/m)
    assert.match(apis, /revokeQueued: \(id, wf\) => sessionStore\.revokeQueuedFeedback\(id, wf\)/)
    assert.match(apis, /revokeSession: id => sessionStore\.revokeFeedback\(id\)/)
    assert.match(apis, /getSession: id => sessionsApi\.get\(id\)/)
  })

  it('撤回前取本机内容：追加取排队列表里的那条，会话回复取正文最长的那份', () => {
    assert.match(bodyOf(view, /function capturedQueuedAppend\(id: number\) \{$/m), /sessionStore\.queuedFeedbacks\.find\(x => x\.id === id\)/)
    const s = bodyOf(view, /function capturedSessionReply\(sessionId: string\) \{$/m)
    assert.match(s, /sessionStore\.currentWorkflowSessions/)
    assert.match(s, /\(b\.response_text\?\.length \?\? 0\) - \(a\.response_text\?\.length \?\? 0\)/)
  })

  it('条目记的工作流 = 输入区绑定的工作流（放回输入框只放进它所属的工作流），模板传给输入区的是同一个值', () => {
    assert.match(
      view,
      /const dockWorkflowId = computed\(\(\) => sessionStore\.selectedSession\?\.workflow_id \|\| sessionStore\.selectedSession\?\.session_id \|\| 'default'\)/,
    )
    assert.match(view, /<FeedbackInputDock[^>]*:workflow-id="dockWorkflowId"/s)
  })

  it('对账时机：页面启动、切换工作流、重连实时流、恢复在线、页面重新可见；卸载时全部清掉', () => {
    assert.match(view, /onMounted\(\(\) => \{\s*void nextTick\(\(\) => reconcilePendingRetracts\(\)\)/)
    assert.match(view, /window\.addEventListener\('online', onRetractTrigger\)/)
    assert.match(view, /document\.addEventListener\('visibilitychange', onRetractTrigger\)/)
    assert.match(view, /watch\(dockWorkflowId, \(\) => void nextTick\(\(\) => reconcilePendingRetracts\(\)\), \{ flush: 'post' \}\)/)
    assert.match(view, /watch\(\(\) => sessionStore\.sseConnected, connected => \{\s*if \(connected\) void reconcilePendingRetracts\(true\)/)
    const unmount = view.slice(view.indexOf('retractDisposed = true'))
    assert.match(unmount, /clearTimeout\(retractTimer\)/)
    assert.match(unmount, /window\.removeEventListener\('online', onRetractTrigger\)/)
    assert.match(unmount, /document\.removeEventListener\('visibilitychange', onRetractTrigger\)/)
    const trigger = bodyOf(view, /const onRetractTrigger = \(\) => \{$/m)
    assert.match(trigger, /document\.visibilityState !== 'hidden'/)
    assert.match(trigger, /reconcilePendingRetracts\(true\)/)
  })

  it('一轮对账只跑一轮、跑完按结果重排定时器；卸载后不再排', () => {
    const body = bodyOf(view, /async function reconcilePendingRetracts\(force = false\) \{$/m)
    assert.match(body, /if \(retractRunning \|\| retractDisposed\) return/)
    assert.match(body, /retractRunning = false/)
    assert.match(body, /scheduleRetractTimer\(next\)/)
    assert.match(body, /r\.reports\.forEach\(rep => reportRetract\(rep, false\)\)/, '对账补上的结果按「对账」的说法提示，不是按用户刚点撤回')
    assert.match(body, /\{ workflowId: dockWorkflowId\.value, force \}/, '只处理当前输入区所属工作流的条目')
    const sched = bodyOf(view, /function scheduleRetractTimer\([^\n]*\) \{$/m)
    assert.match(sched, /if \(retractDisposed \|\| ms === null\) return/)
  })

  it('提示：对账补上的、被拒的、还没确认的各有说法；对账中不重复弹「还没确认 / 放不回去」', () => {
    const body = bodyOf(view, /function reportRetract\(report: RetractReport, fromClick: boolean\) \{$/m)
    assert.match(body, /if \(outcome\.status === 'busy'\) return/, '连点被挡掉的那一次什么提示都不弹（否则会落进最后的「还没确认」分支）')
    assert.match(body, /'撤回已确认，内容已放回输入框'/)
    assert.match(body, /'撤回结果还没确认'/)
    assert.match(body, /'撤回失败：' \+ outcome\.reason/)
    assert.match(body, /\} else if \(fromClick\) \{\s*toast\.warning\('撤回结果还没确认'/, '「还没确认」只在用户刚点撤回时弹')
    assert.match(body, /if \(fromClick\) \{\s*toast\.warning\('撤回已生效'/, '「放不回去」只在用户刚点撤回时弹')
    assert.match(body, /retractedToast\(c\.agentNotified \?\? c\.delivered\)/, '追加撤回成功沿用原来的提示')
    // 「还没确认」与后来的结果是同一条撤回的前后两段：按这一条的编号收起，不让「还没确认」和「已确认」同时挂着；连点也只留一条
    assert.match(body, /const pendingToastId = `retract-pending:\$\{entry\.kind\}:\$\{entry\.targetId\}`/, '提示编号要精确到这一条撤回')
    assert.match(body, /if \(outcome\.status !== 'pending'\) toast\.dismiss\(pendingToastId\)/, '结果出来时先收起「还没确认」')
    assert.match(body, /toast\.warning\('撤回结果还没确认', \{\s*id: pendingToastId,/, '「还没确认」带上编号，连点只留一条')
  })

  it('仓库：撤回追加 = 发请求 + 校准排队列表（适配器靠它把列表对上）；输入区的 restoreFor 仍拒绝别的工作流', () => {
    const store = read('stores/session.ts')
    const revoke = bodyOf(store, /async function revokeQueuedFeedback\([^\n]*\) \{$/m)
    assert.ok(revoke.indexOf('fetchQueuedFeedbacks(') > revoke.indexOf('sessionsApi.revokeQueued('))
    assert.match(revoke, /return res\.revoked/)
    const dock = read('components/feedback/FeedbackInputDock.vue')
    assert.match(bodyOf(dock, /function restoreFor\([^\n]*\): boolean \{$/m), /boundWorkflowId !== wId\) return false/)
  })

  it('类型：撤回结果带 already_revoked；草稿库的淘汰名单带 retract: 前缀', () => {
    assert.match(read('api/types.ts'), /already_revoked\?: boolean/)
    assert.match(read('lib/localDraft.ts'), /UNEVICTABLE_SCOPE_PREFIXES: readonly string\[\] = \[UNEVICTABLE_SCOPE_PREFIX, 'retract:'\]/)
    assert.match(read('lib/retractPending.ts'), /export const RETRACT_SCOPE_PREFIX = 'retract:'/)
  })
})
