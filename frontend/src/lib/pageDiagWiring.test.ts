import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { diag } from './pageDiag'

// 网页诊断模式（#290）的接线：源码级防线。行为在浏览器里的验证见 e2e/diag-mode.mjs。
// 要守住的是「诊断设施默认不记任何东西 = 面包屑只在显式开着诊断时才有成本」，以及三个怀疑点都挂在开关后面（默认值：所有设备 tail、触屏另有 ime，?rm_diag=off 退回旧行为）。

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'pageDiagWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

const LIST = 'components/feedback/preview-view/PreviewMessageList.vue'

describe('诊断模式的接线（#290）', () => {
  it('没有浏览器环境（单元测试）时诊断运行时是惰性的：没有任何显式开关，行为上只带默认的 tail（#317），其余都关', () => {
    assert.equal(diag.active, false)
    assert.deepEqual([...diag.flags], [])
    assert.deepEqual([...diag.defaulted], ['tail'])
    for (const f of ['tail', 'tailbar', 'tailfill'] as const) assert.equal(diag.on(f), true, f)
    for (const f of ['ime', 'trace', 'vv', 'jank'] as const) assert.equal(diag.on(f), false, f)
    assert.doesNotThrow(() => {
      diag.start()
      diag.crumb('x', { a: 1 }, true)
      diag.beat()
      diag.stop()
    })
    assert.deepEqual(diag.pending(), [])
  })

  it('会话列表：细条与有界前瞻各挂一个开关（默认开：桌面 #317、触屏 #296，?rm_diag=off 可关）；开关在模块加载时取一次', () => {
    const list = read(LIST)
    assert.match(list, /import \{ diag \} from '\.\.\/\.\.\/\.\.\/lib\/pageDiag'/)
    assert.match(list, /const TAIL_BAR = diag\.on\('tailbar'\)/)
    assert.match(list, /const TAIL_BOUNDED = diag\.on\('tailfill'\)/)
    assert.match(list, /const DIAG = diag\.active/)
    // 细条：模板里按 TAIL_BAR 渲染
    assert.match(list, /v-if="TAIL_BAR && tailStart > 0"/)
    // 旧路径的三处：探测用 shouldFillNow、滚动每次都探测、补齐不受额度限制——都以 TAIL_BOUNDED 为界
    assert.match(list, /if \(!TAIL_BOUNDED\) \{[\s\S]*?shouldFillNow\(offsetInContainer\(container, first\)\)/)
    assert.match(list, /const movedUp = !TAIL_BOUNDED \|\|/)
    // （#353：补齐对所有间隙通用，「全部展开」的标记按间隙记在 gapExpandAll 里）
    assert.match(list, /if \(TAIL_BOUNDED && !force && !expandAll\) \{/)
    // 其它间隙的细条同样受 TAIL_BAR 管；窗口只在 GAP_WINDOWED（= TAIL_BOUNDED）时推广到末尾以外的间隙，关掉就回到 #353 之前
    assert.match(list, /v-if="TAIL_BAR && gapKey !== TIMELINE_TAIL_KEY && gapStartOf\(gapKey\) > 0"/)
    assert.match(list, /const GAP_WINDOWED = TAIL_BOUNDED/)
    assert.match(list, /if \(TAIL_BOUNDED\) \{\s*\n\s*lastSize = \{/)
  })

  it('面包屑只在开着诊断时才有成本：每处 diag.crumb 前都先判 DIAG（热路径上不为它建对象）', () => {
    const list = read(LIST)
    // 去掉受 DIAG 保护的语句（块形式与单行形式），剩下的源码里不该再有 diag.crumb( ——除了专门的滚动面包屑函数
    const stripped = list
      .replace(/^[ \t]*if \(DIAG\) \{[\s\S]*?\n[ \t]*\}\n/gm, '')
      .replace(/^[ \t]*if \(DIAG\) [^\n]*\n/gm, '')
      .replace(/function diagScrollCrumb\([\s\S]*?\n\}\n/, '')
    assert.ok(!/diag\.crumb\(/.test(stripped), '有 diag.crumb 没有被 if (DIAG) 保护')
    assert.ok(!/diagScrollCrumb\(/.test(stripped.replace(/function diagScrollCrumb/, '')), 'diagScrollCrumb 的调用也要受 DIAG 保护')
    // 补齐一批的三个关键点都有面包屑：渲染之前（立刻写盘）、Vue 更新之后、版面保持之后
    for (const k of ['fill:begin', 'fill:ticked', 'fill:done']) assert.match(list, new RegExp(`diag\\.crumb\\('${k}'`), k)
    assert.match(list, /diag\.crumb\('fill:begin',[\s\S]*?\}, true\)/, 'fill:begin 要立刻写进本地存储（崩溃前的最后一条）')
  })

  it('输入法守卫：桌面默认不挂（#288 之前的行为），开关 ime 或触屏默认才挂（#296）；让位标记照旧绑到输入区', () => {
    const view = read('views/FeedbackView.vue')
    assert.match(view, /import \{ diag \} from '\.\.\/lib\/pageDiag'/)
    assert.match(view, /const \{ suspended: dockImeSuspended \} = diag\.on\('ime'\) \? useImeFocusGuard\(\) : \{ suspended: ref\(false\) \}/)
    assert.match(view, /<FeedbackInputDock[\s\S]{0,400}?dock-ime-suspended/)
  })

  it('应用外壳：启动守护、挂徽标；换页记一条面包屑（只在开着诊断时）', () => {
    const app = read('App.vue')
    assert.match(app, /import DiagBadge from '\.\/components\/DiagBadge\.vue'/)
    assert.match(app, /installDiagBrowserHooks\(\)/)
    assert.match(app, /if \(diag\.active\) \{\s*\n\s*const route = useRoute\(\)\s*\n\s*watch\(\(\) => route\.path, p => diag\.crumb\('route', \{ p \}, true\)/)
    assert.match(app, /<DiagBadge \/>/)
  })

  it('徽标：疑似崩溃时用 diagApi 上报（kind = crash-suspect），成功才从本地撤掉；手动上报是 manual', () => {
    const badge = read('components/DiagBadge.vue')
    assert.match(badge, /diagApi\.reportPage\(\{ kind: 'crash-suspect', flags: p\.payload\.flags, payload: p\.payload \}\)/)
    assert.match(badge, /sentIds\.value\.push\(res\.id\)\s*\n\s*diag\.settle\(p\.id\)/)
    assert.match(badge, /diagApi\.reportPage\(\{ kind: 'manual'/)
    const api = read('api/client.ts')
    assert.match(api, /api\.post\('\/diag\/page-reports', body\)/)
  })

  it('软键盘视口实验（#296）：vv 只在开关打开时才改 viewport meta，而且趁应用还没创建；index.html 里不写死（默认行为不变）', () => {
    const main = read('main.ts')
    assert.match(main, /import \{ diag \} from '\.\/lib\/pageDiag'/)
    assert.match(main, /if \(diag\.on\('vv'\)\) applyViewportMode\(document, 'resizes-visual'\)/)
    assert.ok(main.indexOf("applyViewportMode(document, 'resizes-visual')") < main.indexOf('createApp(App)'), 'meta 要在应用创建之前改')
    const html = readFileSync(join(srcDir(), '..', 'index.html'), 'utf8')
    assert.match(html, /<meta name="viewport"/)
    assert.ok(!/interactive-widget/.test(html), 'interactive-widget 不能写进 index.html：它只该在诊断开关 vv 打开时由脚本追加')
  })

  it('视口节奏探针（#296）：应用外壳在启动守护之后挂；探针自己再判一次开关，默认一个监听器都不挂', () => {
    const app = read('App.vue')
    assert.match(app, /import \{ installViewportRhythm \} from '\.\/lib\/viewportRhythm'/)
    assert.match(app, /installDiagBrowserHooks\(\)\s*\n[^\n]*\n\s*installViewportRhythm\(\)/)
    const probe = read('lib/viewportRhythm.ts')
    assert.match(probe, /if \(installed \|\| typeof window === 'undefined' \|\| !rt\.active \|\| !rhythmEnabled\(rt\)\) return/)
    // 探针只读视口、不写任何样式 / 属性
    assert.ok(!/\.style\.|setProperty|classList\.(add|remove|toggle)|setAttribute|\.dataset\./.test(probe.replace(/\/\/[^\n]*/g, '')), '探针不应往页面上写东西')
  })

  it('卡顿录制（#296）：只有诊断徽标能启动它；探针只读页面、不碰文字内容；默认不挂监听器；上报种类是 record', () => {
    const badge = read('components/DiagBadge.vue')
    assert.match(badge, /import \{ recorder, recordHeadline, type RecordPayload, type RecStatus \} from '\.\.\/lib\/diagRecorder'/)
    assert.match(badge, /diagApi\.reportPage\(\{ kind: 'record', flags: p\.flags, payload: p \}\)/)
    assert.match(badge, /recorder\.start\(\)/)
    // 录制中点徽标 = 停止并上报；自动停止（到时间）不会自动上报
    assert.match(badge, /function onBadgeClick\(\): void \{\s*\n\s*if \(rec\.value\.phase === 'recording'\) void stopAndSendRec\(\)/)
    // 其它源码都不碰录制器
    for (const rel of ['App.vue', 'main.ts', 'lib/pageDiag.ts', 'lib/viewportRhythm.ts', LIST, 'views/FeedbackView.vue']) {
      assert.ok(!/recorder\.start\(|diagRecorder/.test(read(rel)), `${rel} 不该碰录制器`)
    }
    const src = read('lib/diagRecorder.ts')
      .replace(/\/\*[\s\S]*?\*\//g, '')
      .replace(/\/\/[^\n]*/g, '')
    // 只读：不写样式 / 属性 / 类名 / 内容
    assert.ok(!/\.style\.|setProperty|classList\.(add|remove|toggle)|setAttribute|\.dataset\.|\.innerHTML|\.textContent\s*=|\.value\s*=/.test(src), '录制探针不应往页面上写东西')
    // 不读文字内容：不碰文本、选区、输入的字符
    assert.ok(!/\.textContent|\.innerText|getSelection|inputType|\.data\b|\.value\b/.test(src), '录制探针不应读取任何文字内容')
    // 默认一个监听器都不挂：attach 只在 start() 里调用一次，模块加载时不挂
    assert.equal((src.match(/env\.attach\(/g) ?? []).length, 1)
    assert.match(src, /start\(\) \{[\s\S]*?env\.attach\(handlers\)/)
    assert.ok(!/addEventListener\(/.test(src.slice(0, src.indexOf('function browserAttach'))), '浏览器胶水之外不挂监听器')
    assert.match(read('api/client.ts'), /kind: 'crash-suspect' \| 'manual' \| 'record'/)
  })

  it('触屏默认值（#296，Q179 / Q180）：用 pointer: coarse 判定；只影响行为开关 diag.on，诊断设施只看显式开关 diag.active；「关闭诊断」不关默认', () => {
    const src = read('lib/pageDiag.ts')
    assert.match(src, /coarse: \(\) => hasWindow && window\.matchMedia\?\.\('\(pointer: coarse\)'\)\.matches === true/)
    // active / flags 只看显式开关；on() 看生效开关（显式 + 触屏默认）
    assert.match(src, /const active = flags\.length > 0/)
    assert.match(src, /on: \(f: DiagFlag\) => flagOn\(effective, f\)/)
    // 徽标、路由面包屑、视口节奏探针都以 diag.active 为准（默认的手机页面没有徽标、没有面包屑、不写存储）
    const badge = read('components/DiagBadge.vue')
    assert.match(badge, /v-if="diag\.active && !quiet"/)
    assert.match(badge, /v-if="diag\.active \|\| pending\.length > 0 \|\| sentIds\.length > 0"/)
    assert.match(read('App.vue'), /if \(diag\.active\) \{/)
    assert.match(read('lib/viewportRhythm.ts'), /!rt\.active/)
    // 徽标上的「关闭诊断」只清显式设置（default），不用 off：off 会把手机上的默认优化也永久关掉
    assert.match(badge, /u\.searchParams\.set\('rm_diag', 'default'\)/)
    assert.ok(!/searchParams\.set\('rm_diag', 'off'\)/.test(badge), '关闭诊断不能写成 off')
    // 默认值只通过 diag.on 起作用：别处不直接读 effective / defaulted 来改行为（徽标面板只展示）
    for (const rel of ['App.vue', 'main.ts', 'views/FeedbackView.vue', LIST, 'lib/viewportRhythm.ts']) {
      assert.ok(!/diag\.(effective|defaulted)/.test(read(rel)), `${rel} 不该直接读 diag.effective / diag.defaulted`)
    }
  })

  it('页面抖动取证（#305）：jank 开关默认关；采集端只读、默认不挂监听器；只有应用外壳在开关打开时才安装；上报走 manual（payload.jank）', () => {
    const app = read('App.vue')
    assert.match(app, /import \{ installJankRecorder, jankRecorder \} from '\.\/lib\/jankRecorder'/)
    assert.match(app, /installViewportRhythm\(\)\s*\n[^\n]*\n\s*installJankRecorder\(\)/)
    // 看实际路径（换会话也算一次切换），记路由模板（报告里不带会话标识）
    assert.match(app, /if \(jankRecorder\.running\) watch\(\(\) => route\.path, \(\) => jankRecorder\.route\(route\.matched\[route\.matched\.length - 1\]\?\.path \?\? route\.path\), \{ immediate: true \}\)/)
    const src = read('lib/jankRecorder.ts')
      .replace(/\/\*[\s\S]*?\*\//g, '')
      .replace(/\/\/[^\n]*/g, '')
    // 安装函数自己再判一次开关：没开什么都不做
    assert.match(src, /if \(!rt\.flags\.includes\('jank'\)\) return false/)
    // 只读：不写样式 / 属性 / 类名 / 内容；不读文字内容、选区、输入的字符
    assert.ok(!/\.style\.|setProperty|classList\.(add|remove|toggle)|setAttribute|\.dataset\.|\.innerHTML|\.textContent|\.innerText|getSelection|inputType/.test(src), '抖动采集不应往页面上写东西、也不该读文字内容')
    // 默认一个监听器都不挂：两个观察器只在 JankHost 的 observeShifts / observeDom 里创建（start 才调用）；也没有 addEventListener
    assert.equal((src.match(/new PerformanceObserver\(/g) ?? []).length, 1)
    assert.equal((src.match(/new MutationObserver\(/g) ?? []).length, 1)
    assert.ok(!/addEventListener\(/.test(src))
    assert.match(src, /observeShifts: cb => \{[\s\S]*?new PerformanceObserver\(/)
    assert.match(src, /observeDom: cb => \{[\s\S]*?new MutationObserver\(/)
    // 版面偏移与增删都只记「标签、类名、data-testid」：元素一律经 describeNode 描述
    assert.match(src, /describeNode\(s\.node\)/)
    // 徽标：抖动段只在 jank 开关打开时渲染；上报仍是 manual，jank 记录随 diag.snapshot() 带上
    const badge = read('components/DiagBadge.vue')
    assert.match(badge, /const jankOn = diag\.flags\.includes\('jank'\)/)
    assert.match(badge, /v-if="jankOn" class="space-y-1\.5 border-t border-border pt-2" data-testid="diag-jank"/)
    assert.match(badge, /data-testid="diag-jank-send" @click="sendManual"/)
    assert.match(read('lib/pageDiag.ts'), /const value = provider \? safe\(provider, null\) : null/)
    // 其它源码都不碰采集器（它只该由应用外壳安装、由徽标读取）
    for (const rel of ['main.ts', 'lib/pageDiag.ts', 'lib/viewportRhythm.ts', 'lib/diagRecorder.ts', LIST, 'views/FeedbackView.vue']) {
      assert.ok(!/jankRecorder|installJankRecorder/.test(read(rel).replace(/\/\/[^\n]*/g, '')), `${rel} 不该碰抖动采集器`)
    }
  })

  it('抖动设施（#305）只在这些文件里（拿掉时按这张清单一处不漏）', () => {
    const holders = [
      'App.vue',
      'components/DiagBadge.vue',
      'components/settings/DiagnosticsSettings.vue',
      'lib/pageDiag.ts',
      'lib/diagPanel.ts',
      'lib/jank.ts',
      'lib/jankRecorder.ts',
    ]
    for (const rel of holders) assert.match(read(rel), /#305/, `${rel} 应当带 #305 标注，方便日后清理`)
  })

  it('诊断设施只在这些文件里（拿掉时按这张清单一处不漏）', () => {
    const holders = [
      'App.vue',
      'main.ts',
      'views/FeedbackView.vue',
      LIST,
      'components/DiagBadge.vue',
      'api/client.ts',
      'lib/pageDiag.ts',
      'lib/viewportRhythm.ts',
      'lib/diagRecorder.ts',
    ]
    for (const rel of holders) assert.match(read(rel), /#290/, `${rel} 应当带 #290 标注，方便日后清理`)
  })
})
