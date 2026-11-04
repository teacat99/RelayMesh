// 运行：pnpm --dir frontend run test:unit
// 性能守卫（#198 手机唤起输入法时页面很卡）：只做源码文本扫描，防止已经量出代价的写法被改回去。
// 量出来的事实（只读探针 scripts/e2e-terminal/ro/keyboard-prod.sh，生产预览页约 1.96 万个节点）：
//   - 页面上每一个正在运行的 CSS 动画（哪怕只改 opacity / transform）都会在每一帧强制主线程重算样式；
//   - 54 个「排队加载」占位各自 animate-pulse，是视口变化时主线程开销的大头：去掉后，逐步缩放视口模拟键盘弹出的任务时间
//     248 → 176 ms（收起 375 → 168 ms）。
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, it } from 'node:test'

// 单元测试从 frontend 目录运行（见 installCommand.test.ts 里读 ../internal/... 的写法）。
const src = (rel: string) => readFileSync(resolve(process.cwd(), 'src', rel), 'utf8')

describe('消息卡片里不放持续动画的占位（#198）', () => {
  it('「排队加载」占位是静态的：一页里可能有几十个，持续动画会让每一帧都重算样式', () => {
    for (const file of ['components/feedback/preview-view/PreviewAttachments.vue']) {
      const lines = src(file).split('\n')
      let found = 0
      lines.forEach((line, i) => {
        if (!line.includes('排队加载')) return
        found++
        // 占位的外层 <div …> 在文字之前的几行内（取最近的一个）。
        const start = [lines[i - 1], lines[i - 2], lines[i - 3]].find(l => l?.includes('<div'))
        assert.ok(start, `${file}:${i + 1} 找不到「排队加载」占位的外层 <div>`)
        assert.ok(!start.includes('animate-pulse'), `${file}:${i + 1} 的「排队加载」占位不应带 animate-pulse：${start.trim()}`)
      })
      assert.ok(found >= 1, `${file} 里应至少有一处「排队加载」占位（没有了就说明这条守卫该删了）`)
    }
  })
})

describe('输入栏高度不被视口变化改写（#198）', () => {
  it('handleWindowResize 只夹实际高度，不把夹过的值写回本机记忆', () => {
    const text = src('components/feedback/FeedbackInputDock.vue')
    const m = text.match(/function handleWindowResize\(\) \{([\s\S]*?)\n\}/)
    assert.ok(m, '找不到 handleWindowResize')
    // 只看代码，不看注释（注释里会解释「以前存回 localStorage」）。
    const body = m[1]
      .split('\n')
      .filter(l => !l.trim().startsWith('//'))
      .join('\n')
    assert.ok(!body.includes('saveDockHeight') && !body.includes('localStorage'), `视口变化不应写本机记忆：${body.trim()}`)
    assert.ok(body.includes('preferredDockHeight'), '应按「想要的高度」夹，输入法收起后才能恢复')
    assert.ok(body.includes('isDraggingResize'), '拖动期间不应被改回去')
  })
})

// ───────── #296 高度变化的整体性能
// 量出来的事实（scripts/e2e-terminal/perf/，报告 .cursor/planning/2026-10-30-296-height-perf-report.md）：
//   - 往 <html> / <body> 上写一个样式（继承属性如 cursor / user-select，或根元素上的自定义属性），浏览器无法知道谁在用它，整页重算样式：
//     生产页面（约 3 万个元素）一次 203 ms，手机上约 0.6～0.8 秒。输入栏拖动开始 / 结束、软键盘导致夹高、悬浮操作条变尺寸时都要付一次；
//   - 输入栏的 150 ms 高度过渡让每一帧都重排整列。
// 这几条守卫防止它们被改回去。ExecMesh 终端页的 --exec-keybar-height（只在辅助条尺寸变化时写）不在这条路径上，不在守卫范围内。

/** 去掉注释（行注释、块注释、模板里的 HTML 注释），只留代码；注释里会解释「以前怎么写」。 */
function stripComments(text: string): string {
  return text
    .replace(/<!--[\s\S]*?-->/g, '')
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/(^|[^:\w'"`])\/\/[^\n]*/g, '$1')
}

/** 包含某个选择器的 CSS 规则的选择器文本（去掉注释后，往回找最近的 { 与它前面的边界）。 */
function enclosingSelector(css: string, idx: number): string {
  const open = css.lastIndexOf('{', idx)
  const boundary = Math.max(css.lastIndexOf('}', open), css.lastIndexOf('{', open - 1), css.lastIndexOf(';', open))
  return css.slice(boundary + 1, open).trim()
}

describe('高度变化路径不往根上写样式（#296）', () => {
  const DOCK = 'components/feedback/FeedbackInputDock.vue'
  const VIEW = 'views/FeedbackView.vue'
  const SONNER = 'components/ui/sonner/Sonner.vue'

  it('输入栏 / 会话页 / 提示条：不往 <html> / <body> 上写样式、变量、类', () => {
    for (const file of [DOCK, VIEW, SONNER]) {
      const code = stripComments(src(file))
      assert.ok(!/document\.(documentElement|body)\.style\b/.test(code), `${file} 不应写 document.documentElement.style / document.body.style`)
      assert.ok(!/document\.(documentElement|body)\.classList\b/.test(code), `${file} 不应改 <html> / <body> 的类`)
      assert.ok(!/(documentElement|body)\.style\.(setProperty|userSelect|cursor)/.test(code), `${file} 不应往根上写 setProperty / userSelect / cursor`)
    }
  })

  it('提示条的三个量走共享状态：输入栏与会话页写，Sonner 包装组件读并写在 <Toaster> 自己的根元素上', () => {
    const dock = stripComments(src(DOCK))
    assert.match(dock, /import \{ setToastAnchor \} from '\.\.\/\.\.\/lib\/toastAnchor'/)
    // 挂载 / 拖动结束 / 窗口夹高 三处写输入栏高度，ResizeObserver 写悬浮条高度
    assert.ok((dock.match(/setToastAnchor\(\{ dockHeight: /g) ?? []).length >= 3, '输入栏高度应在挂载、保存、窗口夹高三处写入共享状态')
    assert.match(dock, /setToastAnchor\(\{ floatingOffset: Math\.ceil\(h \+ 8\) \}\)/)
    const view = stripComments(src(VIEW))
    assert.match(view, /import \{ setToastAnchor \} from '\.\.\/lib\/toastAnchor'/)
    assert.match(view, /setToastAnchor\(\{ sidebarWidth: w \}\)/)
    const sonner = stripComments(src(SONNER))
    assert.match(sonner, /import \{ toastAnchor, toastAnchorStyle \} from '@\/lib\/toastAnchor'/)
    assert.match(sonner, /const anchorStyle = computed\(\(\) => \(isExec\.value \? undefined : toastAnchorStyle\(toastAnchor\)\)\)/)
    assert.match(sonner, /:style="anchorStyle"/)
  })

  it('globals.css 里这三个变量的使用方都在 [data-sonner-toaster] 之内（变量只写在提示条身上，别处读不到）', () => {
    const css = src('assets/globals.css').replace(/\/\*[\s\S]*?\*\//g, '') // CSS 只有块注释；不能套用 JS 的行注释规则（url(//…) 之类会被误删）
    let found = 0
    for (const name of ['--input-dock-height', '--input-dock-floating-offset', '--sidebar-current-width']) {
      let from = 0
      for (;;) {
        const i = css.indexOf(`var(${name}`, from)
        if (i < 0) break
        found++
        from = i + 1
        const sel = enclosingSelector(css, i)
        assert.ok(sel.includes('[data-sonner-toaster]'), `${name} 的使用方不在提示条之内：${sel}`)
      }
    }
    assert.ok(found >= 4, `应当找到这三个变量在 globals.css 里的使用方（找到 ${found} 处）；没有了就说明这条守卫该改了`)
  })

  it('拖动输入栏：全页光标 / 防选中由透明遮罩承担（Teleport 到 body，只在拖动期间存在），拖动函数里不碰 body', () => {
    const raw = src(DOCK)
    const code = stripComments(raw)
    assert.match(raw, /<Teleport to="body">\s*<div\s+v-if="isDraggingResize"\s+data-testid="dock-drag-shield"/)
    assert.match(raw, /data-testid="dock-drag-shield"[\s\S]{0,120}class="fixed inset-0 [^"]*cursor-row-resize[^"]*select-none/)
    for (const fn of ['startResizeDrag', 'handleResizePointerUp', 'handleResizePointerMove']) {
      const m = code.match(new RegExp(`function ${fn}\\([^)]*\\) \\{([\\s\\S]*?)\\n\\}`))
      assert.ok(m, `找不到 ${fn}`)
      assert.ok(!/document\.body|userSelect|\.cursor\b/.test(m[1]), `${fn} 不应再碰 body / userSelect / cursor：${m[1].trim()}`)
    }
  })

  it('组件卸载时把拖动监听摘掉（拖到一半被切走，不能留着）', () => {
    const code = stripComments(src(DOCK))
    assert.match(code, /function detachResizeDragListeners\(\) \{[\s\S]*?removeEventListener\('pointermove', handleResizePointerMove\)[\s\S]*?removeEventListener\('pointerup', handleResizePointerUp\)[\s\S]*?removeEventListener\('pointercancel', handleResizePointerUp\)[\s\S]*?\n\}/)
    assert.match(code, /onUnmounted\(\(\) => \{[\s\S]*?detachResizeDragListeners\(\)/)
  })

  it('输入栏根元素没有高度过渡（150 ms 的 transition-[height] 让夹高 / 复位时每一帧都重排整列）', () => {
    const raw = src(DOCK)
    const start = raw.indexOf('data-testid="feedback-dock"')
    assert.ok(start > 0, '找不到输入栏根元素')
    const end = raw.indexOf('\n  >', start)
    assert.ok(end > start, '找不到输入栏根元素的开始标签结尾')
    const tag = raw.slice(start, end)
    assert.ok(!/transition/.test(tag), `输入栏根元素不应带 transition：${tag.slice(0, 400)}`)
    assert.match(tag, /height: `\$\{inputDockHeight\}px`/)
  })
})
