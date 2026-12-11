// 恢复胶囊提醒（#348）网页端的接线检查：判定与文案在 capsuleReminder.test.ts 里测了，
// 这里守住「服务端事件 → 仓库重取 → 黄条」这条链：事件名对不上、监听被删，页面上只会表现为
// 「保存了胶囊黄条还挂着」，单靠类型检查发现不了。
// 单测是编译到缓存目录里跑的，只能按源码文本检查；真实的交互由 e2e（capsule-reminder 套件）覆盖。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'capsuleReminderWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

/** 取 session.ts 里某个 SSE 事件的监听整段（监听都写在 4 个空格缩进的 `eventSource.addEventListener(…)` 里，以同缩进的 `})` 收尾）。 */
function listener(src: string, name: string): string {
  const m = src.match(new RegExp(`addEventListener\\('${name}'[\\s\\S]*?\\n    \\}\\)\\n`))
  assert.ok(m, `找不到 ${name} 的监听`)
  return m[0]
}

describe('恢复胶囊提醒（#395）接线：会改变判定的服务端事件都要让仓库重取', () => {
  const session = read('stores/session.ts')
  const store = read('stores/capsuleReminder.ts')

  it('checkpoint_saved：除了记下最近一次保存，还要让恢复胶囊提醒的仓库按这个工作流重取——保存之后黄条当场收起', () => {
    const body = listener(session, 'checkpoint_saved')
    // 要放在 payload?.workflow_id 的判断里（紧跟在记录最近一次保存的赋值之后、判断的右花括号之前）：载荷没有工作流编号就什么都不做
    assert.match(
      body,
      /if \(payload\?\.workflow_id\) \{\n\s+lastCheckpointEvent\.value = \{[^}]*\}\n(?:\s*\/\/[^\n]*\n)*\s*useCapsuleReminderStore\(\)\.onServerEvent\(payload\)\n      \}\n    \}\)/
    )
  })

  it('后端保存胶囊之后广播的就是这个事件名，载荷带 workflow_id（前端按它判断是不是正在看的那个会话）', () => {
    const repo = join(srcDir(), '..', '..')
    const mcp = readFileSync(join(repo, 'internal', 'mcp', 'tools_context.go'), 'utf8')
    assert.match(mcp, /onUpdate\("checkpoint_saved", map\[string\]any\{"workflow_id": args\.WorkflowID,/)
    // 广播发生在落库之后：重取时读到的一定是新胶囊
    assert.match(mcp, /s\.store\.SaveCheckpoint\(ctx, cp\)[\s\S]*?s\.onUpdate\("checkpoint_saved"/)
  })

  it('三类会改变判定的服务端事件（配置变了 / 扫描与处理函数广播 / 胶囊保存了）各自都接到了仓库的 onServerEvent', () => {
    for (const name of ['notify_prefs_updated', 'capsule_reminder_changed', 'checkpoint_saved']) {
      assert.match(listener(session, name), /useCapsuleReminderStore\(\)\.onServerEvent\(/, `${name} 应当让恢复胶囊提醒的仓库重取`)
    }
  })

  it('仓库的 onServerEvent：只有「正在看的就是这个会话」才重取这个会话（别的会话保存胶囊不发请求），设置页清单开着才重取清单', () => {
    const fn = store.match(/function onServerEvent\(payload\?: [^\n]*\) \{[\s\S]*?\n  \}\n/)
    assert.ok(fn, '找不到 onServerEvent')
    assert.match(fn[0], /if \(watched\.value && \(!wf \|\| wf === watched\.value\)\)/)
    assert.match(fn[0], /void refresh\(watched\.value\)/)
    assert.match(fn[0], /if \(listActive > 0\)/)
    // 连续事件合并成一次重取（一次操作常同时触发 capsule_reminder_changed 与 notify_prefs_updated / checkpoint_saved）
    assert.match(fn[0], /window\.clearTimeout\(watchDebounce\)/)
  })

  it('默认配置下 track 不留任何正在看的会话——保存事件到来时没有人在 watched，整条链路零请求', () => {
    const fn = store.match(/function track\(wf: string, eligible: boolean\) \{[\s\S]*?\n  \}\n/)
    assert.ok(fn, '找不到 track')
    assert.match(fn[0], /if \(!wf \|\| !eligible\) \{\s*\n\s*watched\.value = ''/)
  })
})
