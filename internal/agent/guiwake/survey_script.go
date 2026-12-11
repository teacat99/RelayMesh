package guiwake

// 勘察（survey.go，#324）时注入页面的辅助脚本。和 scripts.go 的页面脚本一样，它是 Go 源码里的常量，而不是 go:embed 的文件：
// Agent 侧代码指纹（internal/agentrev）只看 Go 源码，嵌入的资源它看不见——改了脚本却不改指纹，主机就不知道这次改动要不要升级。
//
// 它只读：getBoundingClientRect / getComputedStyle / elementFromPoint / 读属性；不派发事件、不改节点、不碰网络与存储、不导航，
// 只在 window.__rmSurvey 上挂一个辅助对象，收尾时删除。参数（选择器、遮盖档位、排除词与入口词）以 JSON 字面量传进去，只是数据。
// policy_test.go 对它做与 scripts.go 同一套「禁用能力」的检查；survey_test.go 另外检查它没有任何会写的调用。
// 点击与输入从来不由页面脚本做：脚本只算出「该点哪个坐标」，点击走 CDP 的 Input.dispatchMouseEvent。
const surveyHelperJS = `(function(CFG){
  const sel = CFG.sel, mode = CFG.redact // 'normal' | 'all' | 'none'
  const norm = s => String(s == null ? '' : s).replace(/[\u200b\ufeff]/g, '').replace(/\s+/g, ' ').trim()
  const vis = el => {
    if (!el || !el.isConnected) return false
    const r = el.getBoundingClientRect()
    if (!(r.width > 0 && r.height > 0)) return false
    const cs = getComputedStyle(el)
    return cs.visibility !== 'hidden' && cs.display !== 'none' && Number(cs.opacity) > 0
  }
  const disabled = b => !!(b.disabled || b.getAttribute('aria-disabled') === 'true')
  function fnv(s) { let h = 0x811c9dc5; for (let i = 0; i < s.length; i++) { h ^= s.charCodeAt(i); h = Math.imul(h, 0x01000193) >>> 0 } return h.toString(16).padStart(8, '0') }
  // 文字遮盖：normal = 路径 / 网址 / 邮箱形态、含长数字或 UUID、或超过 24 个字符的只留长度与形态；all = 全部文字只留长度；none = 原文
  function rt(s) {
    s = norm(s)
    if (s === '') return ''
    if (mode === 'none') return s
    const chars = Array.from(s)
    if (mode === 'all') return { m: 'text', n: chars.length }
    let shape = ''
    if (/[\\/]/.test(s) || /^[a-zA-Z]:/.test(s) || /^~/.test(s)) shape = 'path'
    else if (/[a-z]+:\/\//i.test(s)) shape = 'url'
    else if (/@/.test(s)) shape = 'email'
    else if (/[0-9a-f]{8}-[0-9a-f]{4}-/i.test(s) || /\d{5,}/.test(s)) shape = 'id'
    else if (chars.length > 24) shape = 'long'
    return shape ? { m: shape, n: chars.length } : s
  }
  const idShort = id => id ? fnv(id) : ''
  const rectOf = el => { const r = el.getBoundingClientRect(); return [Math.round(r.left), Math.round(r.top), Math.round(r.width), Math.round(r.height)] }
  const side = () => { const l = document.querySelectorAll(sel.sidebar); return l.length === 1 ? l[0] : null }
  const inSkip = el => !!(el.closest && (el.closest(sel.sidebar) || el.closest(sel.bubble)))

  // ── 对话框 / 确认 / 错误提示（#331）：计数改用「人眼真能看到、会挡住点击」的口径 ──
  // vis() 只看有宽高、非 display:none / visibility:hidden、元素自身 opacity>0；它会把窗口外、藏在透明父层里、被祖先裁掉、
  // 只给读屏器看的小盒子也数成对话框（#324：用户在真实窗口里什么都没看到，程序却报了 1 个）。
  // blockerInfo 对每个命中的元素算出各项信号：n=1 表示全部通过（算数），why 列出没通过的项。blockersLoose 仍按 vis() 的旧口径计数
  // （与 Agent 现行脚本一致）：两个数字不同，就说明 Agent 现行口径会数到看不见的元素。
  // 只记外形：role、aria-label 与文字的长度、位置尺寸、类名前几项、data-* 的名字、往上 3 层的标签；不记文字内容（redact=none 才多记前 80 个字符）。
  function blockerInfo(el) {
    const r = el.getBoundingClientRect()
    const loose = vis(el)
    let eff = 1
    for (let p = el; p && p.nodeType === 1; p = p.parentElement) {
      const op = Number(getComputedStyle(p).opacity)
      if (op === op) eff *= op
    }
    const hid = !!(el.closest && el.closest('[aria-hidden="true"],[inert]'))
    const ix = Math.max(0, Math.min(r.right, innerWidth) - Math.max(r.left, 0))
    const iy = Math.max(0, Math.min(r.bottom, innerHeight) - Math.max(r.top, 0))
    const inView = ix >= 8 && iy >= 8
    let top = false
    if (inView) {
      const hit = document.elementFromPoint(Math.max(r.left, 0) + ix / 2, Math.max(r.top, 0) + iy / 2)
      top = !!hit && (el === hit || el.contains(hit))
    }
    const modal = el.getAttribute('aria-modal') === 'true'
    const why = []
    if (!loose) why.push('no_box')
    else {
      if (eff <= 0.02) why.push('transparent')
      if (hid) why.push('aria_hidden')
      if (!inView) why.push('outside_window')
      else if (!top && !modal) why.push('covered_or_clipped')
    }
    const o = { n: why.length === 0 ? 1 : 0, t: el.tagName.toLowerCase(), rc: rectOf(el), op: Math.round(eff * 100) / 100, vw: [Math.round(ix), Math.round(iy)] }
    if (why.length) o.why = why
    const g = n => el.getAttribute(n)
    if (g('role')) o.r = g('role')
    if (modal) o.am = 1
    if (g('aria-label')) o.al = Array.from(g('aria-label')).length
    if (g('aria-labelledby')) o.lb = 1
    const full = norm(el.textContent)
    o.tl = Array.from(full).length
    const cls = (typeof el.className === 'string' ? el.className : '').split(/\s+/).filter(Boolean).slice(0, 4).map(c => c.slice(0, 40))
    if (cls.length) o.c = cls
    const dn = Array.from(el.attributes).filter(at => at.name.startsWith('data-')).slice(0, 6).map(at => at.name.slice(0, 40))
    if (dn.length) o.dn = dn
    const up = []
    for (let p = el.parentElement, i = 0; p && i < 3; p = p.parentElement, i++) {
      const pc = (typeof p.className === 'string' ? p.className : '').split(/\s+/).filter(Boolean)[0]
      up.push(p.tagName.toLowerCase() + (p.getAttribute('role') ? '[' + p.getAttribute('role') + ']' : '') + (pc ? '.' + pc.slice(0, 30) : ''))
    }
    if (up.length) o.up = up
    if (mode === 'none' && full) o.txt = Array.from(full).slice(0, 80).join('')
    return o
  }
  // 计数与外形清单：strict = 人眼可见的个数（预检 / 收尾核对按它判断）；loose = 旧口径；list = 最多 6 个命中元素的外形
  function scanBlockers() {
    const all = Array.from(document.querySelectorAll(sel.blockers))
    const infos = all.map(blockerInfo)
    return { strict: infos.filter(i => i.n === 1).length, loose: all.filter(vis).length, list: infos.slice(0, 6) }
  }

  // ── 骨架：只记标签、角色、aria-label、短文字、data-* 名与值、类名前几项、位置；不记输入框与对话气泡的内容 ──
  function skel(el, depth, budget) {
    if (!el || budget.n >= budget.max) return null
    budget.n++
    const o = { t: el.tagName.toLowerCase() }
    const g = n => el.getAttribute(n)
    if (g('role')) o.r = g('role')
    if (g('aria-label')) o.a = rt(g('aria-label'))
    if (g('aria-haspopup')) o.hp = g('aria-haspopup')
    if (g('aria-expanded')) o.ex = g('aria-expanded')
    if (g('aria-selected')) o.sel = g('aria-selected')
    if (g('type')) o.ty = g('type')
    if (g('placeholder')) o.ph = rt(g('placeholder'))
    if (g('title')) o.ti = rt(g('title'))
    if (g('contenteditable') != null) o.ce = 1
    if (disabled(el)) o.dis = 1
    const d = {}
    for (const at of Array.from(el.attributes)) {
      if (!at.name.startsWith('data-')) continue
      // 会话 / 面板的编号属性：只留名字，不留值
      d[at.name] = /agent-id|conversation|editor-agent|section-id/i.test(at.name) ? '(id)' : rt(at.value)
    }
    if (Object.keys(d).length) o.d = d
    const cls = (typeof el.className === 'string' ? el.className : '').split(/\s+/).filter(Boolean).slice(0, 6).map(c => c.slice(0, 40))
    if (cls.length) o.c = cls
    if (!vis(el)) o.v = 0
    o.rc = rectOf(el)
    if (!o.ce) {
      const own = Array.from(el.childNodes).filter(n => n.nodeType === 3).map(n => n.textContent).join(' ')
      const tx = rt(own)
      if (tx !== '') o.tx = tx
    }
    if (o.t === 'svg' || o.ce || el.matches(sel.bubble) || depth <= 0) { if (el.children.length) o.more = el.children.length; return o }
    const kids = []
    for (const ch of Array.from(el.children)) {
      if (el.matches && ch.matches && ch.matches(sel.sidebar)) continue
      const k = skel(ch, depth - 1, budget)
      if (k) kids.push(k)
    }
    if (kids.length) o.ch = kids
    if (budget.n >= budget.max) o.cut = 1
    return o
  }

  // ── 总览：预检与收尾核对都用它 ──
  function overview() {
    const sbs = document.querySelectorAll(sel.sidebar)
    const sb = sbs.length === 1 ? sbs[0] : null
    const rows = [], repos = []
    if (sb) {
      for (const r of sb.querySelectorAll(sel.row)) {
        const id = r.getAttribute(sel.rowIdAttr) || ''
        const tr = r.matches(sel.rowTrigger) ? r : r.querySelector(sel.rowTrigger)
        const st = r.querySelector(sel.rowState)
        rows.push({ h: idShort(id), selected: !!(tr && tr.getAttribute(sel.selectedAttr) === sel.selectedValue), state: st ? norm(st.getAttribute('aria-label')) : '' })
      }
      for (const gp of sb.querySelectorAll(sel.repoGroup)) {
        const nb = Array.from(gp.querySelectorAll(sel.newAgent))
        const name = gp.getAttribute(sel.repoAttr) || ''
        repos.push({ h: idShort(name.toLowerCase()), name: name.toLowerCase(), rows: gp.querySelectorAll(sel.row).length, newAgents: nb.length, newEnabled: nb.filter(x => !disabled(x)).length })
      }
    }
    const editors = Array.from(document.querySelectorAll(sel.editor)).map(e => ({
      idEmpty: (e.getAttribute(sel.editorIdAttr) || '') === '', draft: norm(e.textContent) !== '', visible: vis(e),
    }))
    const bs = scanBlockers()
    return {
      sidebars: sbs.length, rows, repos, editors,
      blockers: bs.strict, blockersLoose: bs.loose, blockerList: bs.list,
      win: [innerWidth, innerHeight],
    }
  }
  // 真实的选中会话编号（只在内存里用来收尾时点回去，不进报告）
  function selectedRowId() {
    const sb = side(); if (!sb) return { n: 0, id: '' }
    const hits = []
    for (const r of sb.querySelectorAll(sel.row)) {
      const tr = r.matches(sel.rowTrigger) ? r : r.querySelector(sel.rowTrigger)
      if (tr && tr.getAttribute(sel.selectedAttr) === sel.selectedValue) hits.push(r.getAttribute(sel.rowIdAttr) || '')
    }
    return { n: hits.length, id: hits[0] || '' }
  }
  // 要点击的元素中心点（与 Agent 的取点同一套检查：可见、没有被别的元素盖住）
  function pointOfEl(el) {
    if (!el || !el.isConnected) return { ok: false, code: 'gone' }
    el.scrollIntoView({ block: 'nearest', inline: 'nearest' })
    const r = el.getBoundingClientRect()
    if (!(r.width > 0 && r.height > 0)) return { ok: false, code: 'not_visible' }
    const x = r.left + r.width / 2, y = r.top + r.height / 2
    const hit = document.elementFromPoint(x, y)
    if (!hit || !(el.contains(hit) || hit.contains(el))) return { ok: false, code: 'covered' }
    return { ok: true, x, y }
  }
  function pointOf(kind, arg) {
    const sb = side(); if (!sb && (kind === 'newAgent' || kind === 'row')) return { ok: false, code: 'no_sidebar' }
    if (kind === 'newAgent') {
      const gs = Array.from(sb.querySelectorAll(sel.repoGroup)).filter(g => (g.getAttribute(sel.repoAttr) || '').toLowerCase() === arg)
      if (gs.length !== 1) return { ok: false, code: 'repo_not_found', n: gs.length }
      const bs = Array.from(gs[0].querySelectorAll(sel.newAgent))
      if (bs.length !== 1) return { ok: false, code: bs.length ? 'new_agent_ambiguous' : 'new_agent_missing', n: bs.length }
      if (disabled(bs[0])) return { ok: false, code: 'new_agent_disabled' }
      return pointOfEl(bs[0])
    }
    if (kind === 'row') {
      const rs = Array.from(sb.querySelectorAll(sel.row)).filter(r => (r.getAttribute(sel.rowIdAttr) || '') === arg)
      if (rs.length !== 1) return { ok: false, code: rs.length ? 'row_ambiguous' : 'row_missing', n: rs.length }
      const el = rs[0].matches(sel.rowTrigger) ? rs[0] : rs[0].querySelector(sel.rowTrigger)
      return pointOfEl(el)
    }
    if (kind === 'cand') return pointOfCand(arg)
    if (kind === 'entry') return pointOfEl(S.entries[arg] && S.entries[arg].el)
    return { ok: false, code: 'bad_kind' }
  }

  // ── 状态：展开前后的可见元素对比、候选控件、弹层里的入口 ──
  const S = { region: null, cands: [], entries: [], prev: null, roots: [] }
  // 可见元素的「语义签名」：标签 + 角色 + aria-label + 自己的短文字 + 8 像素栅格上的位置与大小。
  // 对比展开前后用签名而不是元素身份：整页重渲染的界面里元素身份每次都变，签名不变的才是「没变的」。
  function sig(el) {
    const r = el.getBoundingClientRect()
    const own = Array.from(el.childNodes).filter(n => n.nodeType === 3).map(n => n.textContent).join(' ')
    return [el.tagName, el.getAttribute('role') || '', el.getAttribute('aria-label') || '', norm(own).slice(0, 30),
      Math.round(r.left / 8), Math.round(r.top / 8), Math.round(r.width / 8), Math.round(r.height / 8)].join('|')
  }
  function snapshotVisible() {
    const list = [], counts = new Map()
    let n = 0
    for (const el of document.body.querySelectorAll('*')) {
      if (++n > 20000) break
      if (inSkip(el) || !vis(el)) continue
      const k = sig(el)
      counts.set(k, (counts.get(k) || 0) + 1)
      list.push([el, k])
    }
    return { list, counts }
  }
  function findRegion() {
    const eds = Array.from(document.querySelectorAll(sel.editor)).filter(e => vis(e) && (e.getAttribute(sel.editorIdAttr) || '') === '')
    if (eds.length !== 1) return { n: eds.length }
    const ed = eds[0]
    const sb = side()
    let best = ed.closest(sel.shell), levels = 0
    if (!best) {
      best = ed
      let p = ed.parentElement
      for (let i = 0; i < 10 && p && p !== document.body; i++, p = p.parentElement) {
        if (sb && p.contains(sb)) break
        if (p.querySelectorAll('*').length > 800) break
        best = p; levels = i + 1
      }
    }
    S.region = best
    return { n: 1, levels, shell: !!ed.closest(sel.shell), elements: best.querySelectorAll('*').length }
  }
  function region() {
    const f = findRegion()
    if (f.n !== 1) return f
    return { ...f, skel: skel(S.region, 14, { n: 0, max: 500 }) }
  }
  function collectCands() {
    if (!S.region || !S.region.isConnected) { const f = findRegion(); if (f.n !== 1) return [] }
    const ex = new RegExp(CFG.excludeLabel, 'i')
    const list = []
    const seen = new Set()
    const els = S.region.querySelectorAll('[aria-haspopup]:not([aria-haspopup="false"]),[role="combobox"],[aria-expanded]')
    for (const el of els) {
      if (seen.has(el) || !vis(el) || inSkip(el) || el.matches(sel.editor) || el.matches(sel.submit) || el.closest(sel.editor)) continue
      seen.add(el)
      const label = norm(el.getAttribute('aria-label') || '')
      const text = norm(el.textContent).slice(0, 80)
      list.push({ el, label, text, excluded: ex.test(label) || ex.test(text.slice(0, 40)) })
    }
    return list
  }
  function candidates() {
    const list = collectCands()
    S.cands = list
    return list.map((c, i) => ({
      i, t: c.el.tagName.toLowerCase(), r: c.el.getAttribute('role') || '', a: rt(c.label), tx: rt(c.text),
      hp: c.el.getAttribute('aria-haspopup') || '', ex: c.el.getAttribute('aria-expanded') || '',
      excluded: c.excluded, dis: disabled(c.el), rc: rectOf(c.el),
      // 只给 Node 端做「--also-expand」匹配用的原文（Node 端用完即丢，不进报告）
      raw: { a: c.label, tx: c.text },
    }))
  }
  // 候选控件可能因为界面重渲染而换了元素：重新收集后按同一个序号取
  function resolveCand(i) {
    const c = S.cands[i]
    if (!c) return null
    if (c.el.isConnected) return c.el
    findRegion()
    const list = collectCands()
    if (list[i]) S.cands = list
    return list[i] ? list[i].el : null
  }
  function pointOfCand(i) { return pointOfEl(resolveCand(i)) }
  function controlState(i) { const el = resolveCand(i); return el ? { ex: el.getAttribute('aria-expanded') || '' } : { gone: true } }
  // 展开前拍一张可见元素的快照（之后用 popupSince 找新出现的那一块）
  function markVisible() { S.prev = snapshotVisible().counts; return S.prev.size }
  function popupSince() {
    if (!S.prev) return { roots: 0 }
    const now = snapshotVisible()
    const seen = new Map()
    const added = []
    for (const [el, k] of now.list) {
      const c = (seen.get(k) || 0) + 1
      seen.set(k, c)
      if (c > (S.prev.get(k) || 0)) added.push(el)
    }
    const addedSet = new Set(added)
    const roots = added.filter(el => !(el.parentElement && addedSet.has(el.parentElement)))
    S.roots = roots.slice(0, 8)
    S.entries = []
    const addRe = new RegExp(CFG.addEntryText, 'i'), moreRe = new RegExp(CFG.moreEntryText, 'i')
    let options = 0, search = 0, scroll = 0
    const entries = []
    for (const root of S.roots) {
      options += root.querySelectorAll('[role="option"],[role="menuitem"],[role="menuitemradio"],[role="menuitemcheckbox"],[cmdk-item],[data-radix-collection-item],li').length
      search += root.querySelectorAll('input[type="search"],input[type="text"],input:not([type]),[role="searchbox"],[role="combobox"]').length
      for (const x of [root, ...root.querySelectorAll('*')]) {
        const cs = getComputedStyle(x)
        if ((cs.overflowY === 'auto' || cs.overflowY === 'scroll') && x.scrollHeight > x.clientHeight + 2) scroll++
        if (!vis(x)) continue
        const clickable = /^(button|a)$/i.test(x.tagName) || /^(option|menuitem|menuitemradio|button|link)$/.test(x.getAttribute('role') || '')
        if (!clickable) continue
        const text = norm(x.textContent).slice(0, 80)
        const kind = addRe.test(text) ? 'add' : (moreRe.test(text) ? 'more' : '')
        if (!kind) continue
        S.entries.push({ el: x, kind })
        entries.push({ i: S.entries.length - 1, kind, t: x.tagName.toLowerCase(), r: x.getAttribute('role') || '', tx: rt(text) })
      }
    }
    return {
      roots: roots.length, options, hasSearch: search > 0, scrollContainers: scroll, entries,
      skel: S.roots.map(r => skel(r, 10, { n: 0, max: 300 })),
    }
  }
  function popupOpen() { const r = popupSince(); return r.roots > 0 }
  function cleanup() { try { delete window.__rmSurvey } catch (e) { window.__rmSurvey = undefined } return true }

  window.__rmSurvey = { overview, selectedRowId, pointOf, region, candidates, markVisible, popupSince, popupOpen, controlState, cleanup }
  return true
})
`
