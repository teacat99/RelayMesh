// 运行：pnpm --dir frontend run test:unit
// 发送队列（#345）的接线守卫：规则本身在 sendOutbox.test.ts / sendOutboxFlow.test.ts 里用假存储测过；
// 这里只守住「会话页的提交真的走了队列」，防止有人把三个分支改回「先清空输入框、再裸 await 请求」的旧写法。
// 行为（请求失败放回输入框、请求途中刷新后恢复）靠 e2e 守住（scripts/e2e-terminal/e2e/send-outbox.mjs）。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'sendOutboxWiring.test.ts'))) return base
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

describe('会话页提交走发送队列（#345）', () => {
  const view = read('views/FeedbackView.vue')
  const body = bodyOf(view, /async function handleSubmit\([^\n]*\) \{$/m)

  it('handleSubmit 通过 sendWithOutbox 提交，清空输入区只出现在 beforeSend 里', () => {
    assert.match(body, /await sendWithOutbox\(/)
    assert.match(body, /beforeSend:\s*\(\)\s*=>\s*inputDockRef\.value\?\.resetForm\(/, '清空输入区必须在落盘之后、请求之前（beforeSend）')
    assert.equal(body.match(/resetForm\(/g)?.length, 1, 'handleSubmit 里不能再有别处直接清空输入区')
  })

  it('三个分支都没有裸 await 请求：请求只出现在 send 闭包里，并把 onAccepted 传给仓库', () => {
    assert.doesNotMatch(body, /await\s+sessionStore\.(submitFeedback|appendWorkflowFeedback)\(/, '裸 await 失败时没人放回输入框')
    assert.equal(body.match(/\{ onAccepted \}/g)?.length, 3, '三个分支都要把 onAccepted 传下去（服务器一收下就移除备份）')
  })

  it('放回输入框与队列里存的是原始输入（draft），不是拼过追加规则的发送文本', () => {
    assert.match(body, /const raw = data\.draft \?\? \{ text: data\.text, presets: data\.presets \}/)
    assert.match(body, /text: raw\.text, presets: raw\.presets, images: data\.images/)
  })

  it('失败要提示用户（之前是一个没人处理的异常）；已被服务器收下的不当失败处理', () => {
    assert.match(body, /outcome\.status === 'failed'/)
    assert.match(body, /toast\.error\('发送失败：'/)
    assert.match(body, /outcome\.status === 'accepted'/)
  })

  it('放回输入框只放进它所属工作流的输入区；页面启动与切换工作流后各恢复一次', () => {
    assert.match(view, /dock\.restoreFor\(c\.workflowId,/)
    assert.match(view, /onMounted\(\(\) => void nextTick\(recoverInterruptedSends\)\)/)
    assert.match(view, /watch\(feedWorkflowId, \(\) => void nextTick\(recoverInterruptedSends\), \{ flush: 'post' \}\)/)
    assert.match(view, /outboxTimer = setTimeout\(recoverInterruptedSends, r\.nextCheckIn \+ 100\)/)
  })

  it('输入区：提交事件带上原始输入；restoreFor 拒绝绑定在别的工作流上的放回', () => {
    const dock = read('components/feedback/FeedbackInputDock.vue')
    assert.match(dock, /draft: \{ text: responseText\.value, presets: \[\.\.\.selectedPresets\.value\] \}/)
    const restore = bodyOf(dock, /function restoreFor\([^\n]*\): boolean \{$/m)
    assert.match(restore, /boundWorkflowId !== wId\) return false/)
    assert.match(restore, /loadSpecificContent\(data\)/)
    assert.match(dock, /defineExpose\(\{[^}]*restoreFor/)
  })

  it('仓库：服务器一收下（POST 返回）就通知 onAccepted，早于本地补丁与跟进请求', () => {
    const store = read('stores/session.ts')
    const submit = bodyOf(store, /async function submitFeedback\([^\n]*\) \{$/m)
    assert.ok(submit.indexOf('opts.onAccepted?.()') > submit.indexOf('sessionsApi.submit('), 'onAccepted 要在请求返回之后')
    assert.ok(submit.indexOf('opts.onAccepted?.()') < submit.indexOf('applySessionPayload('), 'onAccepted 要早于本地补丁')
    const append = bodyOf(store, /async function appendWorkflowFeedback\([^\n]*\) \{$/m)
    assert.ok(append.indexOf('opts.onAccepted?.()') > append.indexOf('sessionsApi.appendWorkflowFeedback('))
    assert.ok(append.indexOf('opts.onAccepted?.()') < append.indexOf('fetchQueuedFeedbacks('), 'onAccepted 要早于跟进请求（它再慢也不该让备份多留一会儿）')
  })
})
