// 运行：pnpm --dir frontend run test:unit
// 阅读位置记忆（#402）的接线防线：纯逻辑在 readingMemory.test.ts，这里守住「谁在什么时候调它」的源码结构，不被以后的改动悄悄改回去。
// 真实浏览器里的还原精度、不向上跳的断言在 scripts/e2e-terminal/e2e/preview-switch-restore.mjs（带旧版本的负向对照）。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'readingMemoryWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

const PML = read('components/feedback/preview-view/PreviewMessageList.vue')
const VIEW = read('views/FeedbackView.vue')

/** 取一个函数（function 声明）的源码：从 `function name(` 起到下一个顶格的 `}`。 */
function fnBody(src: string, name: string): string {
  const m = src.match(new RegExp(`(?:async )?function ${name}\\b[\\s\\S]*?\\n\\}\\n`))
  assert.ok(m, `找不到函数 ${name}`)
  return m[0]
}

describe('阅读位置记忆（#402）：切换工作流的 watch', () => {
  // 工作流切换分支：从 `if (targetWId !== currentWorkflowId.value) {` 到它的 `return`
  const branch = PML.match(/if \(targetWId !== currentWorkflowId\.value\) \{([\s\S]*?)\n    return\n  \}/)
  assert.ok(branch, '找不到切换工作流的分支')
  const body = branch[1]

  it('watch 收两个参数，切走之前先记位置（在任何重置之前：DOM 此刻还是上一个工作流的）', () => {
    assert.match(PML, /watch\(\(\) => props\.conversationRounds, \(newRounds, oldRounds\) => \{/)
    const capture = body.indexOf('captureReading(currentWorkflowId.value, oldRounds)')
    assert.ok(capture >= 0, '切走之前要调 captureReading')
    for (const reset of ['currentWorkflowId.value = targetWId', 'clearAway()', 'visibleRoundsCount.value = INITIAL_VISIBLE_ROUNDS', 'cancelTailFill()']) {
      const at = body.indexOf(reset)
      assert.ok(at > capture, `${reset} 之前就要先记位置`)
    }
    assert.match(body, /if \(currentWorkflowId\.value && oldRounds\) captureReading/, '第一次载入（没有上一个工作流）与没有旧列表时不记')
  })

  it('到达策略：按记忆与最新待答复轮次选 restore / bottom / default，restore 走 restoreReading，其余贴底', () => {
    assert.match(body, /readingMemory\.recall\(targetWId\)/)
    assert.match(body, /planArrival\(snap, latestPendingId\(newRounds\)\)/)
    assert.match(body, /lastArrival = targetWId \? \{ wf: targetWId, plan \} : null/)
    assert.match(body, /const token = \+\+arrivalToken/)
    assert.match(body, /if \(token === arrivalToken\) \{\s*\n\s*if \(plan === 'restore' && snap\) void restoreReading\(snap, token\)\s*\n\s*else scrollToBottom\(false\)/)
  })

  it('不再无条件 scrollToBottom：那是切回来一律贴底、读到哪都丢掉的根源', () => {
    assert.ok(!/nextTick\(\(\) => \{\s*\n\s*scrollToBottom\(false\)/.test(body), '切换分支的 nextTick 里不能一上来就无条件贴底')
  })
})

describe('阅读位置记忆（#402）：离开会话页', () => {
  it('列表卸载前（去任务清单 / 群聊 / 项目页）也记位置，回来按它还原，而不是用更早一次切换时留下的旧位置', () => {
    const unmount = PML.match(/onBeforeUnmount\(\(\) => \{([\s\S]*?)\n\}\)/)
    assert.ok(unmount, '找不到 onBeforeUnmount')
    assert.match(unmount[1], /if \(currentWorkflowId\.value\) captureReading\(currentWorkflowId\.value, props\.conversationRounds\)/)
    // 要在断开观察器、解开 DOM 引用之前记：卸载过程中 DOM 与滚动状态还是完整的
    const at = unmount[1].indexOf('captureReading(')
    for (const later of ['topObserver.disconnect()', 'pinObserver.disconnect()']) {
      assert.ok(unmount[1].indexOf(later) > at, `${later} 之前就要先记位置`)
    }
  })
})

describe('列表带着内容挂载（去任务清单 / 群聊 / 项目页再回来）：setup 里同步执行的 watch', () => {
  // watch(conversationRounds, …, { immediate: true }) 在 setup 里立刻执行一次；列表带着内容挂载时它走进切换工作流的分支。
  // 分支里用到的 const 要是声明在这个 watch 之后，就撞上暂时性死区（ReferenceError），分支半途中断，页面上只有一条控制台报错——
  // previewSearch 就这样坏了两个月（#402 的 page-leave e2e 暴露）。
  const start = PML.indexOf('watch(() => props.conversationRounds, (newRounds, oldRounds) => {')
  const end = PML.indexOf('}, { deep: true, immediate: true })', start)

  it('找得到这个 watch', () => {
    assert.ok(start >= 0 && end > start, '找不到 watch(conversationRounds, …, { immediate: true })')
  })

  it('消息搜索的状态（previewSearch）只声明一次，而且在这个 watch 之前', () => {
    // 这里不写出组合式函数的名字：previewViewSearch.test.ts 限定了哪些文件可以引用搜索，测试文件不在其列
    const decls = [...PML.matchAll(/^const previewSearch = \w+\(\)$/gm)]
    assert.equal(decls.length, 1, 'previewSearch 只能声明一次')
    assert.ok((decls[0].index ?? Infinity) < start, 'previewSearch 必须声明在 watch(conversationRounds) 之前')
  })

  it('回调里直接引用的顶层 const / let，没有一个声明在这个 watch 之后', () => {
    const body = PML.slice(start, end)
    const after = PML.slice(end)
    const late = new Set<string>()
    for (const m of after.matchAll(/^(?:const|let)\s+(?:(\w+)|\{([^}]+)\}|\[([^\]]+)\])/gm)) {
      if (m[1]) late.add(m[1])
      for (const group of [m[2], m[3]]) {
        if (!group) continue
        for (const part of group.split(',')) {
          const name = part.split(':').pop()?.split('=')[0].trim()
          if (name && /^\w+$/.test(name)) late.add(name)
        }
      }
    }
    const hit = [...late].filter(name => new RegExp(`\\b${name}\\b`).test(body))
    assert.deepEqual(hit, [], `切换工作流的 watch 在 setup 里同步执行，不能引用声明在它之后的变量：${hit.join(', ')}`)
  })
})

describe('阅读位置记忆（#402）：令牌与让位', () => {
  it('beginJump 默认作废还没做完的还原；还原自己摆目标时用 keepArrival 不作废自己', () => {
    const begin = fnBody(PML, 'beginJump')
    assert.match(begin, /function beginJump\(keepArrival = false\)/)
    assert.match(begin, /if \(!keepArrival\) arrivalToken\+\+/)
    const reveal = fnBody(PML, 'revealEntry')
    assert.match(reveal, /beginJump\(opts\.keepArrival\)/)
    const restore = fnBody(PML, 'restoreReading')
    assert.match(restore, /beginJump\(true\)/)
    assert.match(restore, /revealEntry\(entryKey, \{ keepArrival: true, expand: !isStack \}\)/)
  })

  it('显式到底部（scrollToBottom）作废还没做完的还原', () => {
    assert.match(fnBody(PML, 'scrollToBottom'), /arrivalToken\+\+/)
  })

  it('还原的每个等待之后都核对令牌与工作流，过期就放弃', () => {
    const restore = fnBody(PML, 'restoreReading')
    assert.match(restore, /const stale = \(\) => token !== arrivalToken \|\| currentWorkflowId\.value !== wf/)
    const awaits = [...restore.matchAll(/await [^\n]*\n\s*(if \(stale\(\)\) return|[^\n]*\n\s*if \(stale\(\)\) return)/g)]
    assert.ok(awaits.length >= 4, `每个 await 之后都要查 stale（只数到 ${awaits.length} 处）`)
  })

  it('还原用 hold 钉锚点（用户一动手就放手），不是裸写 scrollTop；找不到才贴底', () => {
    const restore = fnBody(PML, 'restoreReading')
    assert.match(restore, /holdAnchor\(container, el, offset\)/)
    assert.ok(!/scrollTop\s*=[^=]/.test(restore), '还原不直接写 scrollTop，位置由 hold 摆放并持续校准')
    assert.match(restore, /bottomUnlessStale\(\)/)
  })

  it('还原进行中（位置还没摆好）又切走，不记新的位置，保留更早的那份', () => {
    const capture = fnBody(PML, 'captureReading')
    assert.match(capture, /restoreInFlightToken !== null\) \{[\s\S]*?\n    return\n  \}/)
    const restore = fnBody(PML, 'restoreReading')
    assert.match(restore, /restoreInFlightToken = token/)
    assert.match(restore, /if \(restoreInFlightToken === token\) restoreInFlightToken = null/)
  })

  it('接着数「离开底部之后的新动态」：还原时把离开时的 awayCursor 放回去', () => {
    const restore = fnBody(PML, 'restoreReading')
    assert.match(restore, /awayCursor\.value = snap\.awayMs/)
    const capture = fnBody(PML, 'captureReading')
    assert.match(capture, /awayMs: atBottom \? null : awayCursor\.value/)
  })
})

describe('阅读位置记忆（#402）：点侧栏的落点', () => {
  it('arrive 对外暴露；切到另一个会话且列表已按记忆定位（restore / bottom）时不再动', () => {
    assert.match(PML, /defineExpose\(\{[\s\S]*?\barrive\b[\s\S]*?\}\)/)
    const arrive = fnBody(PML, 'arrive')
    assert.match(arrive, /if \(opts\.wf && currentWorkflowId\.value && opts\.wf !== currentWorkflowId\.value\) return/)
    assert.match(arrive, /a\.plan !== 'default'\) return/)
    // 老规则的落点：新的待答复卡瞬时到位（不再平滑飞过几万像素），点的还是当前会话时保持平滑
    assert.match(arrive, /scrollToSession\(opts\.pendingSessionId, \{ instant: opts\.switched \}\)/)
    assert.match(arrive, /else scrollToBottom\(false\)/)
  })

  it('scrollToSession 支持 instant：瞬时到位，不做平滑滚动', () => {
    const fn = fnBody(PML, 'scrollToSession')
    assert.match(fn, /opts: \{ instant\?: boolean \} = \{\}/)
    assert.match(fn, /behavior: opts\.instant \? 'instant' : 'smooth'/)
  })

  it('FeedbackView 点侧栏后把落点交给 arrive，不再自己平滑滚到待答复卡头', () => {
    const select = fnBody(VIEW, 'handleSelectItem')
    assert.match(select, /const switched = fromOtherPage \|\| activeItemType\.value !== item\.type \|\| activeItemId\.value !== item\.id/)
    // switched 要在 activeItemId 被改写之前算
    assert.ok(select.indexOf('const switched') < select.indexOf('activeItemId.value = item.id'), 'switched 必须在改写 activeItemId 之前计算')
    assert.match(select, /messageListRef\.value\?\.arrive\(\{\s*\n\s*wf: targetWId,\s*\n\s*switched,/)
    assert.ok(!/messageListRef\.value\?\.scrollToSession\(pendingSessionId\)/.test(select), '不再直接平滑滚到待答复卡')
    assert.ok(!/messageListRef\.value\?\.scrollToBottom\(false\)/.test(select), '不再无条件贴底（切回来的位置由列表按记忆决定）')
  })
})
