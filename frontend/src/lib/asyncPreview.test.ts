// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import { degradedTitle, emptyAsyncPreview, normalizeAsyncPreview, segmentTitle, splitHeader } from './asyncPreview'

// 一份和服务端 NoticeText 同形状的回执头：mode 行、带分条的契约（async: 开头，后面是 (1) (2) …）、auth 行。
const CONTRACT = ['async: 异步对话已生效，工作时不要为了问话而停下来等回复。', '(1) 进度与结论：用 interactive_feedback 且 wait:false 发布。', '(2) 要用户拍板的事：发确认卡。'].join('\n')
const AUTH = 'auth: 默认 [L1] 可回滚的改动直接做；部署、推送、删数据先问。'
const HEADER = ['mode: async', CONTRACT, AUTH].join('\n')

describe('normalizeAsyncPreview：兼容读取，页面拿到的永远是完整结构', () => {
  it('不是对象（缺失 / null / 数组 / 字符串 / 数字）一律得到空结构', () => {
    for (const raw of [undefined, null, [], 'x', 3, true]) {
      assert.deepEqual(normalizeAsyncPreview(raw), emptyAsyncPreview())
    }
    assert.deepEqual(emptyAsyncPreview(), { header: '', tiers: [], auth_line_max: 0, degraded: [], samples: [] })
  })

  it('合法的返回原样读出（字段一个不丢）', () => {
    const raw = {
      header: HEADER,
      tiers: [
        { id: 1, name: '默认', level: 'L1', default: true, line: AUTH, truncated: false },
        { id: 2, name: '谨慎', level: 'L0', default: false, line: 'auth: 谨慎 [L0] 只读', truncated: true },
      ],
      auth_line_max: 300,
      degraded: [{ reason: 'no_hook', text: '没有收到过 hook', line: 'mode: sync（没有收到过 hook）' }],
      samples: [{ id: 'wrapup-blocked', title: '还不能收尾', line: 'wrapup: 还不能收尾——…' }],
    }
    assert.deepEqual(normalizeAsyncPreview(raw), raw)
  })

  it('坏项丢掉、好项保留：没有 line 的档位 / 样例、不认识 reason 的降级行', () => {
    const out = normalizeAsyncPreview({
      header: HEADER,
      tiers: [{ id: 1, name: 'a', level: 'L1', default: true, line: '' }, { id: 2, name: 'b', level: 'L1', default: false, line: 'auth: b [L1]' }, 'junk', null],
      degraded: [{ reason: 'boom', text: '?', line: 'x' }, { reason: 'hook_stale', text: 't', line: 'mode: sync（hook 太久没出现）' }, { reason: 'disabled', text: 't', line: '' }],
      samples: [{ id: 's1', title: 't', line: '' }, { id: 's2', title: 't', line: 'wrapup: x' }, 7],
    })
    assert.deepEqual(out.tiers.map(t => t.id), [2])
    assert.deepEqual(out.degraded.map(d => d.reason), ['hook_stale'])
    assert.deepEqual(out.samples.map(s => s.id), ['s2'])
  })

  it('字段类型不对时收敛：level 只认 L0（其余当 L1），布尔只认 true，数字缺失为 0', () => {
    const out = normalizeAsyncPreview({
      header: 5,
      auth_line_max: -3,
      tiers: [{ id: 'x', name: 9, level: 'L9', default: 'true', line: 'auth: x', truncated: 1 }],
    })
    assert.equal(out.header, '')
    assert.equal(out.auth_line_max, 0)
    assert.deepEqual(out.tiers[0], { id: 0, name: '', level: 'L1', default: false, line: 'auth: x', truncated: false })
    assert.equal(normalizeAsyncPreview({ tiers: [{ id: 1, level: 'L0', line: 'auth: y' }] }).tiers[0].level, 'L0')
  })

  it('不改传入的对象，返回的是新数组', () => {
    const raw = { header: 'h', tiers: [{ id: 1, name: 'a', level: 'L1', default: true, line: 'auth: a [L1]', truncated: false }], degraded: [], samples: [], auth_line_max: 300 }
    const before = JSON.stringify(raw)
    const out = normalizeAsyncPreview(raw)
    assert.equal(JSON.stringify(raw), before)
    assert.notEqual(out.tiers, raw.tiers)
    out.tiers.push({ id: 9, name: 'z', level: 'L1', default: false, line: 'auth: z', truncated: false })
    assert.equal(raw.tiers.length, 1)
  })
})

describe('splitHeader：回执头按行首标记切成几段，不改一个字', () => {
  it('mode / async（含分条）/ auth 三段，各自带着原文', () => {
    const segs = splitHeader(HEADER)
    assert.deepEqual(segs.map(s => s.key), ['mode', 'async', 'auth'])
    assert.equal(segs[0].text, 'mode: async')
    assert.equal(segs[1].text, CONTRACT, '契约的分条（(1)(2)）并进 async 段，不被切开')
    assert.equal(segs[2].text, AUTH)
  })

  it('无损：把各段按换行拼回去，与原文逐字相同', () => {
    for (const h of [HEADER, 'mode: async\nauth: x', 'a: 1\nb: 2\n\nc: 3', 'no marker line\nmode: async', 'mode: async\n']) {
      assert.equal(splitHeader(h).map(s => s.text).join('\n'), h)
    }
  })

  it('新增的标记行（例如以后的 wrapup:）自动成为新的一段，不用改前端', () => {
    const segs = splitHeader(HEADER + '\nwrapup: 收尾说明')
    assert.deepEqual(segs.map(s => s.key), ['mode', 'async', 'auth', 'wrapup'])
  })

  it('开头没有标记的文字归到 key 为空串的头一段；空串得到空数组', () => {
    assert.deepEqual(splitHeader('随便一句\nmode: async').map(s => s.key), ['', 'mode'])
    assert.deepEqual(splitHeader(''), [])
  })

  it('标记要求「小写字母开头 + 冒号 + 空格」：中文开头、分条、缩进行都不是标记', () => {
    assert.deepEqual(splitHeader('mode: async\n(1) a: b\n  indented: x\n中文: y\nAuth: z').map(s => s.key), ['mode'])
  })
})

describe('标题', () => {
  it('已知标记各有不同的标题；不认识的原样带上标记；空标记叫回执头', () => {
    const titles = ['mode', 'async', 'auth'].map(segmentTitle)
    assert.equal(new Set(titles).size, 3)
    assert.ok(titles.every(t => t.length > 4))
    assert.equal(segmentTitle('wrapup'), 'wrapup: 行')
    assert.equal(segmentTitle(''), '回执头')
  })
  it('异步没生效的三种原因各有不同的标题', () => {
    const t = (['no_hook', 'hook_stale', 'disabled'] as const).map(degradedTitle)
    assert.equal(new Set(t).size, 3)
    assert.ok(t.every(x => x.length > 4))
  })
})

// 预览的文字只来自服务端：前端的任何源码（测试除外）里不该出现一份契约的副本。
// 否则契约改了（例如 #376 的收尾说明）、页面与智能体实际收到的就不一致了。
describe('前端没有契约的副本', () => {
  function srcDir(): string {
    for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
      if (existsSync(join(base, 'lib', 'asyncPreview.test.ts'))) return base
    }
    throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
  }
  const walk = (dir: string): string[] =>
    readdirSync(dir, { withFileTypes: true }).flatMap(e => {
      const full = join(dir, e.name)
      if (e.isDirectory()) return walk(full)
      return /\.(ts|vue)$/.test(e.name) && !e.name.endsWith('.test.ts') ? [full] : []
    })

  it('源码里没有契约的开头句与分条原文', () => {
    const phrases = ['异步对话已生效，工作时不要为了问话而停下来等回复', '发布，发完立刻继续干活', '没有答复就是不批准，相关任务置「评审」']
    const files = walk(srcDir())
    assert.ok(files.length > 100, '应扫到足够多的源码文件')
    for (const f of files) {
      const text = readFileSync(f, 'utf8')
      for (const p of phrases) assert.ok(!text.includes(p), `${f} 里不该有契约的副本：${p}`)
    }
  })

  it('预览面板调用服务端接口、按段显示服务端返回的回执头', () => {
    const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')
    const panel = read('components/settings/AsyncContractPreview.vue')
    assert.match(panel, /asyncModeApi\.preview\(\)/)
    assert.match(panel, /splitHeader\(preview\.value\?\.header \?\? ''\)/)
    assert.match(panel, /\{\{ seg\.text \}\}/)
    assert.match(panel, /\{\{ t\.line \}\}/)
    const api = read('api/asyncMode.ts')
    assert.match(api, /api\.get<\{ preview: AsyncPreview \}>\('\/async-mode\/preview'\)/)
    assert.match(api, /normalizeAsyncPreview\(data\?\.preview\)/)
  })
})
