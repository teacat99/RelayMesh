// 运行：pnpm --dir frontend run test:unit
// 预设资源占用曲线的接线防线：入口只在 SDK 预设卡（#401）与开了「记录资源占用」的 CLI 预设卡（#407）上、弹窗读的是 Hub 的曲线接口、
// 三个视图与点数上限和服务端一致、没有引入任何第三方图表库（手写 SVG）；CLI 预设的开关、字段名与服务端、主机守护进程一致。纯逻辑在 launcherCurve.test.ts。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import { CURVE_POINT_LIMIT, CURVE_RETENTION_DAYS, CURVE_VIEWS } from './launcherCurve'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'terminal', 'launcherCurveWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const SRC = srcDir()
const read = (...p: string[]) => readFileSync(join(SRC, ...p), 'utf8')
const LIST = read('components', 'terminal', 'launcher', 'LauncherList.vue')
const DIALOG = read('components', 'terminal', 'launcher', 'LauncherCurveDialog.vue')
const API = read('api', 'terminal.ts')
const PKG = readFileSync(join(SRC, '..', 'package.json'), 'utf8')
const GO = join(SRC, '..', '..', 'internal', 'terminal', 'launcher_curve.go')
const STORE_GO = join(SRC, '..', '..', 'internal', 'store', 'sdk_curve.go')

describe('入口：SDK 预设卡，以及开了「记录资源占用」的 CLI 预设卡（#401、#407）', () => {
  it('清单里有曲线按钮（有曲线的预设才有），点它打开弹窗', () => {
    assert.match(LIST, /import LauncherCurveDialog from '\.\/LauncherCurveDialog\.vue'/)
    assert.match(LIST, /<Button\s+v-if="r\.hasCurve"[\s\S]*?data-testid="`launcher-curve-\$\{r\.l\.id\}`"|<Button\s+v-if="r\.hasCurve"[\s\S]*?:data-testid="`launcher-curve-\$\{r\.l\.id\}`"/)
    assert.doesNotMatch(LIST, /<Button\s+v-if="r\.isSdk"\s+type="button"\s+variant="ghost"\s+size="icon"\s+class="size-8"\s+aria-label="资源占用曲线"/, '入口不再只给 SDK 预设')
    assert.match(LIST, /@click="openCurve\(r\.l\)"/)
    assert.match(LIST, /<LauncherCurveDialog v-model:open="curveOpen" :launcher="curveFor" \/>/)
  })
  it('关弹窗时不清空预设（关闭动画期间标题不闪空）', () => {
    assert.match(LIST, /function openCurve\(l: TerminalLauncher\) \{\s*curveFor\.value = l\s*curveOpen\.value = true\s*\}/)
    assert.doesNotMatch(LIST, /curveFor\.value = null/)
  })
})

describe('弹窗读 Hub 的曲线接口（#401）', () => {
  it('接口：GET /terminal/launchers/:id/curve?view=，返回的就是曲线本身', () => {
    assert.match(API, /launcherCurve: \(id: string, view: CurveViewId\) =>\s*call\(api\.get<LauncherCurve>\(`\/terminal\/launchers\/\$\{enc\(id\)\}\/curve`, \{ params: \{ view \} \}\)\)/)
    assert.match(DIALOG, /terminalApi\.launcherCurve\(l\.id, view\.value\)/)
  })
  it('三个视图的按钮来自 CURVE_VIEWS，默认 3 小时；切换视图会重新读', () => {
    assert.match(DIALOG, /v-for="v in CURVE_VIEWS"/)
    assert.match(DIALOG, /:data-testid="`curve-view-\$\{v\.id\}`"/)
    assert.match(DIALOG, /view\.value = CURVE_DEFAULT_VIEW/)
    assert.match(DIALOG, /function setView\(v: CurveViewId\) \{[\s\S]*?void load\(true\)/)
  })
  it('打开时按间隔自动刷新，关闭 / 卸载时停掉；页面不可见时不读', () => {
    assert.match(DIALOG, /setInterval\(\(\) => \{\s*if \(!document\.hidden\) void load\(false\)\s*\}, CURVE_REFRESH_MS\)/)
    assert.match(DIALOG, /onBeforeUnmount\(\(\) => \{\s*stopTimer\(\)/)
  })
  it('画的东西都在：内存 / 进程 / CPU 三张图、内存上限虚线、新运行竖线、悬停数值、空状态与错误', () => {
    for (const id of ['curve-chart-', 'curve-limit-line', 'curve-run-line', 'curve-hover', 'curve-crosshair', 'curve-empty', 'curve-error', 'curve-summary', 'curve-retention', 'curve-note-gap', 'curve-note-limit']) {
      assert.ok(DIALOG.includes(`data-testid="${id}`) || DIALOG.includes(`:data-testid="\`${id}`), `弹窗里缺 ${id}`)
    }
    assert.match(DIALOG, /stroke-dasharray="6 4"/, '上限是虚线')
    assert.match(DIALOG, /@pointermove="onMove\(\$event, ch\)"/)
    assert.match(DIALOG, /touch-pan-y/, '图上竖向滑动仍然滚动页面（手机上按住横向拖动看数值）')
  })
})

describe('与服务端一致、不引入图表库（#401）', () => {
  it('没有第三方图表库', () => {
    assert.doesNotMatch(PKG, /chart\.js|echarts|d3|apexcharts|highcharts|plotly|uplot|lightweight-charts|recharts/i)
  })
  it('三个视图的点数上限 = 窗口 / 步长（180 / 288 / 336），与 Go 里的定义一致', () => {
    assert.deepEqual(CURVE_VIEWS.map(v => v.id), ['3h', '24h', '7d'])
    assert.deepEqual(CURVE_POINT_LIMIT, { '3h': 180, '24h': 288, '7d': 336 })
    if (!existsSync(GO)) return
    const go = readFileSync(GO, 'utf8')
    const spec = (name: string) => {
      const m = go.match(new RegExp(`"${name}":\\s*\\{Name: "${name}", Window: ([^,]+), StepMin: (\\d+)\\}`))
      assert.ok(m, `Go 里找不到视图 ${name}`)
      const window = m![1]!.split('*').reduce((a, b) => a * Number(b.trim()), 1)
      return window / Number(m![2])
    }
    assert.equal(spec('3h'), CURVE_POINT_LIMIT['3h'])
    assert.equal(spec('24h'), CURVE_POINT_LIMIT['24h'])
    assert.equal(spec('7d'), CURVE_POINT_LIMIT['7d'])
  })
  it('保存 7 天，与 Hub 的保留期一致', () => {
    assert.equal(CURVE_RETENTION_DAYS, 7)
    if (!existsSync(STORE_GO)) return
    assert.match(readFileSync(STORE_GO, 'utf8'), /SDKCurveRetentionMinutes\s*=\s*7 \* 24 \* 60/)
  })
})

describe('CLI 预设的资源曲线（#407）接线', () => {
  const FORM = read('components', 'terminal', 'launcher', 'LauncherForm.vue')
  const LAUNCHER_TS = read('lib', 'terminal', 'launcher.ts')
  const goOf = (...p: string[]) => join(SRC, '..', '..', ...p)

  it('清单：入口由 presetHasCurve 决定，运行里的资源一行带上「预设是否开着采样」', () => {
    assert.match(LIST, /hasCurve: isRun && presetHasCurve\(l\)/)
    assert.match(LIST, /sdkRes: last \? sdkResourceInfo\(last, \{ sampling: isStatsPreset\(l\) \}\) : null/)
    assert.match(LIST, /import \{[^}]*\bisStatsPreset\b[^}]*\bpresetHasCurve\b[^}]*\} from '\.\.\/\.\.\/\.\.\/lib\/terminal\/launcher'/)
  })

  it('表单：「记录资源占用」只在 CLI 引擎下出现，勾选绑定草稿的 resourceStats，开着时才说明限制', () => {
    assert.match(FORM, /<div v-if="!isSdk" class="space-y-1" data-testid="run-resourcestats-field">/)
    assert.match(FORM, /<input v-model="form\.run\.resourceStats" type="checkbox"[^>]*data-testid="run-resourcestats"/)
    assert.match(FORM, /<div v-if="form\.run\.resourceStats"[^>]*data-testid="run-resourcestats-notes">/)
    // 两条会让曲线落空的提醒：非 Linux 主机、没填工作流编号（Hub 不监视就没有曲线）
    assert.match(FORM, /v-if="hostIsWindows \|\| hostIsMac"[^>]*data-testid="run-resourcestats-os"/)
    assert.match(FORM, /v-if="!form\.run\.workflow\.trim\(\)"[^>]*data-testid="run-resourcestats-workflow"/)
    // 默认关闭、会多出资源行、要升级 Agent 这几件事必须写明
    const block = FORM.slice(FORM.indexOf('data-testid="run-resourcestats-field"'), FORM.indexOf('data-testid="run-resourcestats-workflow"'))
    for (const phrase of ['默认关闭', 'Linux 主机', 'Agent 要升级', 'system/rm_stats']) assert.ok(block.includes(phrase), `说明里缺「${phrase}」`)
  })

  it('草稿只在 CLI 引擎下提交 resource_stats，没勾不带（所见即所存）', () => {
    assert.match(LAUNCHER_TS, /\} else if \(r\.resourceStats === true\) \{\s*\/\/[^\n]*\n\s*out\.resource_stats = true/)
    assert.match(LAUNCHER_TS, /\.\.\.\(r\?\.engine !== 'sdk' && r\?\.resource_stats === true \? \{ resourceStats: true \} : \{\}\)/)
  })

  it('弹窗：标题下的说明与空状态按预设的引擎说，曲线数据来源（垫片 / 主机守护进程）不写错', () => {
    assert.match(DIALOG, /const engine = computed<'sdk' \| 'cli'>\(\(\) => \(props\.launcher\?\.run\?\.engine === 'sdk' \? 'sdk' : 'cli'\)\)/)
    assert.match(DIALOG, /\{\{ curveIntro\(engine\) \}\}/)
    assert.match(DIALOG, /\{\{ emptyText\(curve\.view, engine\) \}\}/)
    assert.doesNotMatch(DIALOG, /桥进程组的内存、进程数与 CPU：垫片每隔几秒采样/, '这句话已经挪进 curveIntro（按引擎说）')
  })

  it('类型与字段名和 Hub、主机守护进程一致（resource_stats / store_mb / stats_sec）', () => {
    assert.match(API, /resource_stats\?: boolean/)
    assert.match(API, /store_mb\?: number/)
    const store = goOf('internal', 'store', 'terminal_launcher_run.go')
    const view = goOf('internal', 'terminal', 'run_sdk.go')
    const proto = goOf('internal', 'termproto', 'runs.go')
    if (existsSync(store)) assert.match(readFileSync(store, 'utf8'), /ResourceStats bool `json:"resource_stats,omitempty"`/)
    if (existsSync(view)) assert.match(readFileSync(view, 'utf8'), /StoreMB int64 `json:"store_mb,omitempty"`/)
    if (existsSync(proto)) assert.match(readFileSync(proto, 'utf8'), /StatsSec int\s+`json:"stats_sec,omitempty"`/)
  })
})
