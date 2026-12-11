// 运行：pnpm --dir frontend run test:unit
// 预设运行「停止」按钮的接线（#408）：源码级防线。行为在浏览器里的验证见 scripts/e2e-terminal/e2e/session-quick-run.mjs 的「4b」「4c」。
// 要守住的是：运行一开始智能体状态就是「工作中」、「运行」收起，所以「停止」必须在同一个位置接上；会话页底部与启动器清单共用一份「停止中」登记；
// 停止只需要登录（走取消运行的接口，不经过解锁）。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'terminal', 'stopWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

const QUICK = 'components/feedback/SessionQuickRun.vue'
const LIST = 'components/terminal/launcher/LauncherList.vue'
const PAGE = 'components/terminal/run/RunPresetsPage.vue'
const STORE = 'stores/sessionLaunchers.ts'

describe('「停止」按钮的接线（#408）', () => {
  it('会话页底部：运行进行中时「停止」顶替「运行」（同一个位置、v-if / v-else-if），两步确认、走 store 的 stop', () => {
    const src = read(QUICK)
    const stopAt = src.indexOf('data-testid="session-quick-stop"')
    const runAt = src.indexOf('data-testid="session-quick-run"')
    assert.ok(stopAt > 0 && runAt > stopAt, '「停止」应在「运行」之前、与它互斥')
    assert.match(src, /v-if="stopView"/)
    assert.match(src, /v-else-if="q\.mode !== 'hidden'"/)
    assert.match(src, /launchers\.stop\(s\.runId, props\.workflowId\)/)
    assert.match(src, /STOP_ARM_MS/)
    assert.match(src, /:disabled="stopView\.phase === 'stopping'"/)
    // 运行本身仍走 store 的 run（确认窗没有被改动）
    assert.match(src, /launchers\.run\(wf, p\.id\)/)
    // 轮询隔离（#388）：智能体状态仍按会话取，不读整张表
    assert.match(src, /agent\.entryFor\(props\.workflowId\)/)
  })

  it('启动器清单：「运行中…」旁有「停止」，两步确认后向外发 stop-run；页面接上并共用 store 的登记', () => {
    const list = read(LIST)
    assert.match(list, /:data-testid="`launcher-stop-\$\{r\.l\.id\}`"/)
    assert.match(list, /emit\('stop-run', run\)/)
    assert.match(list, /runStoppable\(r\.last\)/)
    assert.match(list, /stopRequests\?: StopRequests/)
    const page = read(PAGE)
    assert.match(page, /@stop-run="stopRun"/)
    assert.match(page, /:stop-requests="sessionLaunchers\.stopRequests"/)
    assert.match(page, /sessionLaunchers\.stop\(r\.run_id, props\.workflowId\)/)
  })

  it('store：登记与请求在一处——先登记「停止中」、请求失败撤销、成功后读新视图；只走取消运行的接口（只需登录，不解锁）', () => {
    const store = read(STORE)
    assert.match(store, /withStopRequest\(stopRequests\.value, runId, Date\.now\(\)\)/)
    assert.match(store, /withoutStopRequest\(stopRequests\.value, runId\)/)
    assert.match(store, /useTerminalStore\(\)\.cancelOtherRun\(runId\)/)
    assert.match(store, /if \(wf\) await refresh\(wf\)/)
    assert.match(store, /return \{[^}]*stopRequests[^}]*\bstop\b[^}]*\}/)
    assert.ok(!/unlock|requestUnlock|ensureUnlocked/i.test(store.slice(store.indexOf('async function stop('), store.indexOf('return {'))), '停止不该要求解锁')
  })
})
