// 软键盘弹起时页面怎么变（viewport meta 的 interactive-widget），#296 / P2 的灰度落点。纯函数，不碰 DOM（DOM 只通过一个最小的结构类型传进来，便于单测）。
//
// 背景：会话页的根容器是 h-[100dvh]。浏览器默认（或用户的手机实际表现）是「软键盘弹起时布局视口随之缩小」（resizes-content）：
// 输入法逐帧缩小视口时，每一帧都要整页重排（输入法动画 10 步 ≈ 20 次布局），页面信息被「挤压」。
// interactive-widget=resizes-visual 把行为改成「布局视口不变，只缩小可视视口，由浏览器把可视视口平移到焦点所在处」：
// 固定高度的版面不再重排，页面信息整体「抬升」——就是「固定高度容器 + 页面信息抬升」在浏览器原生层的做法。
// 同时，焦点在输入栏之外的输入框时，输入栏留在布局视口底部、被键盘盖住即可，不再被顶上来（输入栏自己的输入框聚焦时，浏览器把它平移进可视区）。
//
// 它只在诊断开关 ?rm_diag=vv 打开时才生效（默认关；见 lib/pageDiag.ts 与 main.ts）：不同浏览器 / WebView 的表现不一，必须由用户在真机上验证后才可能成为默认。
// 生效与否、实际是「缩布局视口」还是「只缩可视视口」，由 lib/viewportRhythm.ts 的观测探针记下来，随诊断报告上送。

export type InteractiveWidget = 'resizes-visual' | 'resizes-content' | 'overlays-content'

const KEY = 'interactive-widget'

/** viewport meta 的 content 是「键=值」的列表，分隔符是逗号（Chrome 也认分号）。 */
function splitContent(content: string | null | undefined): string[] {
  return (content ?? '')
    .split(/[,;]/)
    .map(s => s.trim())
    .filter(Boolean)
}

function keyOf(part: string): string {
  const eq = part.indexOf('=')
  return (eq < 0 ? part : part.slice(0, eq)).trim().toLowerCase()
}

/** content 里 interactive-widget 的值（小写）；没写就是 null。 */
export function readInteractiveWidget(content: string | null | undefined): string | null {
  for (const part of splitContent(content)) {
    if (keyOf(part) !== KEY) continue
    const eq = part.indexOf('=')
    const value = eq < 0 ? '' : part.slice(eq + 1).trim().toLowerCase()
    return value || null
  }
  return null
}

/**
 * 把 content 里的 interactive-widget 设成给定值：其余键值原样保留、顺序不变；已经写了就原地改，没写就追加到末尾；
 * 重复写了多遍的只留第一处。分隔符统一成「, 」（与 index.html 里现有的写法一致）。重复调用结果不变。
 */
export function withInteractiveWidget(content: string | null | undefined, mode: InteractiveWidget): string {
  const out: string[] = []
  let placed = false
  for (const part of splitContent(content)) {
    if (keyOf(part) === KEY) {
      if (!placed) out.push(`${KEY}=${mode}`)
      placed = true
      continue
    }
    out.push(part)
  }
  if (!placed) out.push(`${KEY}=${mode}`)
  return out.join(', ')
}

/** 够用的最小结构：真实的 Element 直接满足。 */
export interface ViewportMetaLike {
  getAttribute(name: string): string | null
  setAttribute(name: string, value: string): void
}

export interface ViewportDocLike {
  querySelector(selector: string): ViewportMetaLike | null
}

/**
 * 把页面的 viewport meta 改成指定的软键盘行为。返回生效后的 content；页面里没有 viewport meta 返回 null；
 * 已经是这个值就不写（浏览器对 meta 的每次改写都要重新处理视口）。
 */
export function applyViewportMode(doc: ViewportDocLike, mode: InteractiveWidget): string | null {
  const meta = doc.querySelector('meta[name="viewport"]')
  if (!meta) return null
  const before = meta.getAttribute('content') ?? ''
  if (readInteractiveWidget(before) === mode) return before
  const after = withInteractiveWidget(before, mode)
  meta.setAttribute('content', after)
  return after
}
