// 运行：pnpm --dir frontend run test:unit
// 预设资源占用曲线的接线防线：入口只在 SDK 预设卡（#401）与开了「记录资源占用」的 CLI 预设卡（#407）上、弹窗读的是 Hub 的曲线接口、
// 三个视图与点数上限和服务端一致、没有引入任何第三方图表库（手写 SVG）；CLI 预设的开关、字段名与服务端、主机守护进程一致。纯逻辑在 launcherCurve.test.ts。
// 末尾另有同一个预设表单上的「额外参数与命令预览」（#435）接线防线。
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

// 同一个预设表单上的另一组接线防线（#435，没有另开测试文件）：额外参数输入框与命令预览。纯逻辑（草稿 ↔ 提交、校验）在 launcher.test.ts。
describe('CLI 预设的额外参数与命令预览（#435）接线', () => {
  const FORM = read('components', 'terminal', 'launcher', 'LauncherForm.vue')
  const goOf = (...p: string[]) => join(SRC, '..', '..', ...p)
  const between = (src: string, from: string, to: string) => {
    const a = src.indexOf(from)
    const b = src.indexOf(to, a + from.length)
    assert.ok(a >= 0 && b > a, `找不到片段：${from} … ${to}`)
    return src.slice(a, b)
  }

  it('输入框：Hub 下发了上限（认识这个字段）才显示；SDK 引擎平时藏起来，已经写了内容时留着并报错；绑定草稿的 extraArgs', () => {
    assert.match(FORM, /<div v-if="limits\.runExtraArgs > 0 && \(!isSdk \|\| form\.run\.extraArgs\?\.trim\(\)\)"[^>]*data-testid="run-extra-args-field">/)
    assert.match(FORM, /v-model="form\.run\.extraArgs"[\s\S]*?data-testid="run-extra-args"/)
    assert.match(FORM, /data-testid="run-error-extraargs"/)
    // 说明里要写明：Hub 不解释、Hub 自己拼的参数不能写、只对哪种引擎与主机有效、会出现在记录里别放密钥
    const help = between(FORM, 'data-testid="run-extra-args-help"', 'data-testid="run-command-preview"')
    for (const phrase of ['Hub 不解释', '--resume', '--workspace', '--output-format', 'Cursor CLI 引擎', 'Windows 主机', '不要放密钥']) {
      assert.ok(help.includes(phrase), `说明里缺「${phrase}」`)
    }
  })

  it('命令预览：读服务端的只读接口、防抖重算、旧版 Hub（404）整块不显示；请求里只有影响命令的几项', () => {
    assert.match(API, /launcherPreview: \(body: LauncherPreviewRequest\) =>\s*call\(api\.post<\{ preview: LauncherCommandPreview \}>\('\/terminal\/launchers\/preview', body\)\)/)
    assert.match(FORM, /terminalApi\.launcherPreview\(req\)/)
    assert.match(FORM, /useDebounceFn\(\(\) => void loadCmdPreview\(\), 350\)/)
    assert.match(FORM, /watch\(previewKey, \(\) => \{\s*if \(!cmdPreviewUnsupported\.value\) void loadCmdPreviewSoon\(\)/)
    assert.match(FORM, /if \(err\.status === 404\) cmdPreviewUnsupported\.value = true/)
    assert.match(FORM, /<div v-if="!cmdPreviewUnsupported"[^>]*data-testid="run-command-preview">/)
    // 提示词、续跑、时限、工作流编号这些不影响命令的改动，不会触发重新计算
    const req = between(FORM, 'const previewRequest', 'const previewKey')
    for (const field of ['prompt', 'max_run_minutes', 'auto_resume', 'workflow_id', 'resource_stats']) assert.ok(!req.includes(field), `请求里不该有 ${field}`)
    for (const field of ['host', 'dir', 'engine', 'bin', 'model', 'conversation_id', 'extra_args', 'posture', 'source']) assert.ok(req.includes(field), `请求里缺 ${field}`)
  })

  it('预览里的 args_error 只在对得上当前草稿时才算数；Windows 主机在保存前提示，先于预览；保存时仍由服务端再校验一次', () => {
    assert.match(FORM, /const freshPreview = computed\(\(\) => \(cmdPreview\.value && cmdPreviewKey\.value === previewKey\.value \? cmdPreview\.value : null\)\)/)
    assert.match(FORM, /if \(hostIsWindows\.value\) e\.extraArgs = WIN_EXTRA_ARGS_MSG\s*else if \(freshPreview\.value\?\.args_error\) e\.extraArgs = freshPreview\.value\.args_error/)
    // 旧结果 / 请求出错时不能让保存按钮被一份过期的预览卡住或放行：校验只认 freshPreview
    assert.doesNotMatch(FORM, /cmdPreview\.value\?\.args_error/)
    assert.match(FORM, /if \(mine !== cmdPreviewSeq\) return\s*\/\/ 又改了选项：这次的结果已经过期/)
  })

  it('草稿提交：写了才带 extra_args（所见即所存，SDK 下也不悄悄丢），没写的预设与以前一个字节不差', () => {
    const lib = read('lib', 'terminal', 'launcher.ts')
    assert.match(lib, /const extra = \(r\.extraArgs \?\? ''\)\.trim\(\)\s*if \(extra\) out\.extra_args = extra/)
    assert.match(lib, /\.\.\.\(typeof r\?\.extra_args === 'string' && r\.extra_args\.trim\(\) !== '' \? \{ extraArgs: r\.extra_args \} : \{\}\)/)
  })

  it('字段名与 Hub 一致：extra_args、launcher_run_extra_args_max，预览的路径与返回字段', () => {
    assert.match(API, /extra_args\?: string/)
    assert.match(API, /launcher_run_extra_args_max\?: number/)
    for (const key of ['command', 'args', 'args_error', 'problems', 'windows', 'note']) assert.match(API, new RegExp(`\\b${key}\\??: `), `接口类型里缺 ${key}`)
    const store = goOf('internal', 'store', 'terminal_launcher_run.go')
    const prefs = goOf('internal', 'terminal', 'prefs.go')
    const rest = goOf('internal', 'terminal', 'rest.go')
    const preview = goOf('internal', 'terminal', 'launcher_preview.go')
    if (existsSync(store)) assert.match(readFileSync(store, 'utf8'), /ExtraArgs string `json:"extra_args,omitempty"`/)
    if (existsSync(prefs)) assert.match(readFileSync(prefs, 'utf8'), /LauncherRunExtraArgsMax\s+int `json:"launcher_run_extra_args_max"`/)
    if (existsSync(rest)) assert.match(readFileSync(rest, 'utf8'), /login\.POST\("\/launchers\/preview", h\.handleLauncherPreview\)/, '预览只读：挂在登录即可的那一组，不要求解锁')
    if (existsSync(preview)) {
      const go = readFileSync(preview, 'utf8')
      for (const tag of ['`json:"command"`', '`json:"args"`', '`json:"args_error,omitempty"`', '`json:"problems"`', '`json:"windows,omitempty"`', '`json:"note,omitempty"`']) {
        assert.ok(go.includes(tag), `Go 的预览结果里缺 ${tag}`)
      }
    }
  })
})
