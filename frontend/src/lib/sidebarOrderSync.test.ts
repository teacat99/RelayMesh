import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { OrderItem } from './sidebarOrder'
import {
  SIDEBAR_ORDER_CACHE_KEY,
  SidebarOrderConflict,
  SidebarOrderSync,
  parseCache,
  type KeyValueStorage,
  type SidebarOrderState,
  type SidebarOrderTransport,
} from './sidebarOrderSync'

// ───────────────────────── 测试替身 ─────────────────────────

function item(id: string, createdAt: string, type: 'feedback' | 'task' = 'feedback', firstCreatedAt?: string): OrderItem {
  return { id, type, created_at: createdAt, first_created_at: firstCreatedAt ?? createdAt }
}

/** 假服务器：真实的版本 / 409 语义；可以让下一次 put 挂起或失败，用来制造「在途期间」与网络错误。 */
class FakeServer {
  version = 0
  keys: string[] = []
  gets = 0
  puts: Array<{ base: number; keys: string[] }> = []
  failGet = false
  failPuts = 0
  private gates: Array<() => void> = []
  hold = false

  readonly api: SidebarOrderTransport = {
    get: async () => {
      this.gets++
      if (this.failGet) throw new Error('offline')
      return { version: this.version, keys: [...this.keys] }
    },
    put: async (base, keys) => {
      this.puts.push({ base, keys: [...keys] })
      if (this.hold) await new Promise<void>(resolve => this.gates.push(resolve))
      if (this.failPuts > 0) {
        this.failPuts--
        throw new Error('boom')
      }
      if (base !== this.version) throw new SidebarOrderConflict({ version: this.version, keys: [...this.keys] })
      this.version++
      this.keys = [...keys]
      return { version: this.version, keys: [...this.keys] }
    },
  }

  /** 放行一个被挂起的 put。 */
  release(): void {
    const gate = this.gates.shift()
    assert.ok(gate, '没有被挂起的 put')
    gate()
  }
  get held(): number {
    return this.gates.length
  }
}

class FakeTimers {
  private seq = 0
  private queue = new Map<number, { fn: () => void; ms: number }>()
  readonly setTimer = (fn: () => void, ms: number): unknown => {
    const id = ++this.seq
    this.queue.set(id, { fn, ms })
    return id
  }
  readonly clearTimer = (handle: unknown): void => {
    this.queue.delete(handle as number)
  }
  get pending(): number {
    return this.queue.size
  }
  /** 依次执行当前排着的定时器（执行中新排的留到下一轮），返回执行了几个。 */
  fire(): number {
    const due = [...this.queue.entries()]
    this.queue.clear()
    for (const [, t] of due) t.fn()
    return due.length
  }
  delays(): number[] {
    return [...this.queue.values()].map(t => t.ms)
  }
}

class MemoryStorage implements KeyValueStorage {
  data = new Map<string, string>()
  failWrites = false
  getItem(k: string): string | null {
    return this.data.get(k) ?? null
  }
  setItem(k: string, v: string): void {
    if (this.failWrites) throw new Error('quota')
    this.data.set(k, v)
  }
}

/** 让所有已就绪的微任务（含 async 函数的后续）跑完。 */
async function settle(): Promise<void> {
  for (let i = 0; i < 4; i++) await new Promise<void>(resolve => setImmediate(resolve))
}

interface Rig {
  server: FakeServer
  timers: FakeTimers
  storage: MemoryStorage
  errors: string[]
  states: number
  items: OrderItem[]
  sync: SidebarOrderSync
}

function rig(opts: { items?: OrderItem[]; server?: Partial<SidebarOrderState>; cache?: SidebarOrderState; maxReplays?: number } = {}): Rig {
  const server = new FakeServer()
  if (opts.server?.version !== undefined) server.version = opts.server.version
  if (opts.server?.keys) server.keys = [...opts.server.keys]
  const timers = new FakeTimers()
  const storage = new MemoryStorage()
  if (opts.cache) storage.setItem(SIDEBAR_ORDER_CACHE_KEY, JSON.stringify(opts.cache))
  const r = { server, timers, storage, errors: [] as string[], states: 0, items: opts.items ?? [] } as Rig
  r.sync = new SidebarOrderSync({
    api: server.api,
    items: () => r.items,
    storage,
    setTimer: timers.setTimer,
    clearTimer: timers.clearTimer,
    onState: () => void r.states++,
    onError: m => void r.errors.push(m),
    maxReplays: opts.maxReplays,
  })
  return r
}

const A = item('a', '2026-11-04T10:00:00Z')
const B = item('b', '2026-11-04T11:00:00Z')
const C = item('c', '2026-11-04T12:00:00Z')

// ───────────────────────── 本机缓存 ─────────────────────────

describe('parseCache', () => {
  it('合法的缓存原样读出', () => {
    assert.deepEqual(parseCache(JSON.stringify({ version: 3, keys: ['feedback:a', 'task:1'] })), { version: 3, keys: ['feedback:a', 'task:1'] })
  })
  it('任何一处形状不对整份丢弃', () => {
    for (const raw of [
      null,
      '',
      'not json',
      '{}',
      JSON.stringify({ version: 0, keys: [] }),
      JSON.stringify({ version: -1, keys: [] }),
      JSON.stringify({ version: 1.5, keys: [] }),
      JSON.stringify({ version: '2', keys: [] }),
      JSON.stringify({ version: 2, keys: 'x' }),
      JSON.stringify({ version: 2, keys: ['ok', 3] }),
      JSON.stringify({ version: 2, keys: Array.from({ length: 5001 }, (_, i) => `task:${i}`) }),
    ]) {
      assert.equal(parseCache(raw), null, String(raw))
    }
  })
})

describe('构造：本机缓存', () => {
  it('有合法缓存就直接启用手动顺序（刷新后不先闪一下旧规则）', () => {
    const r = rig({ cache: { version: 4, keys: ['feedback:b', 'feedback:a'] } })
    assert.equal(r.sync.active, true)
    assert.equal(r.sync.version, 4)
    assert.deepEqual(r.sync.keys, ['feedback:b', 'feedback:a'])
    assert.equal(r.sync.loaded, false)
  })
  it('没有缓存 / 缓存损坏：不启用', () => {
    assert.equal(rig().sync.active, false)
    const r = rig()
    r.storage.setItem(SIDEBAR_ORDER_CACHE_KEY, '{oops')
    const s = new SidebarOrderSync({ api: r.server.api, items: () => [], storage: r.storage })
    assert.equal(s.active, false)
  })
  it('存储读写抛错不影响使用', () => {
    const throwing: KeyValueStorage = {
      getItem: () => {
        throw new Error('denied')
      },
      setItem: () => {
        throw new Error('denied')
      },
    }
    const s = new SidebarOrderSync({ api: new FakeServer().api, items: () => [], storage: throwing })
    assert.equal(s.active, false)
  })
})

// ───────────────────────── 读取 ─────────────────────────

describe('load', () => {
  it('采用服务器的顺序，写本机缓存', async () => {
    const r = rig({ server: { version: 2, keys: ['feedback:b', 'feedback:a'] } })
    await r.sync.load()
    assert.equal(r.sync.loaded, true)
    assert.equal(r.sync.version, 2)
    assert.deepEqual(r.sync.keys, ['feedback:b', 'feedback:a'])
    assert.deepEqual(JSON.parse(r.storage.getItem(SIDEBAR_ORDER_CACHE_KEY)!), { version: 2, keys: ['feedback:b', 'feedback:a'] })
  })

  it('服务器上没有手动顺序（版本 0）：已读到但不启用，也不写缓存', async () => {
    const r = rig()
    await r.sync.load()
    assert.equal(r.sync.loaded, true)
    assert.equal(r.sync.active, false)
    assert.equal(r.storage.getItem(SIDEBAR_ORDER_CACHE_KEY), null)
  })

  it('服务器比本机缓存的版本低（例如库被恢复过）：以服务器为准', async () => {
    const r = rig({ cache: { version: 9, keys: ['feedback:x'] }, server: { version: 2, keys: ['feedback:y'] } })
    await r.sync.load()
    assert.equal(r.sync.version, 2)
    assert.deepEqual(r.sync.keys, ['feedback:y'])
  })

  it('读取失败：保持现状（缓存仍然有效），不标记已读到', async () => {
    const r = rig({ cache: { version: 4, keys: ['feedback:a'] } })
    r.server.failGet = true
    await r.sync.load()
    assert.equal(r.sync.loaded, false)
    assert.equal(r.sync.version, 4)
    assert.deepEqual(r.sync.keys, ['feedback:a'])
  })

  it('更新的读取发出后，更早那次的响应作废', async () => {
    const r = rig({ server: { version: 1, keys: ['feedback:a'] } })
    const first = r.sync.load()
    r.server.version = 2
    r.server.keys = ['feedback:b']
    const second = r.sync.load()
    await Promise.all([first, second])
    assert.equal(r.sync.version, 2)
    assert.deepEqual(r.sync.keys, ['feedback:b'])
  })
})

// ───────────────────────── 升级当天的快照 ─────────────────────────

describe('trySnapshot', () => {
  const items = [A, B, C]

  it('条件不满足时一次请求都不发：没准备好 / 没读到服务器 / 已有手动顺序 / 没有条目', async () => {
    const notReady = rig({ items })
    await notReady.sync.load()
    await notReady.sync.trySnapshot(false)
    assert.equal(notReady.server.puts.length, 0)

    const notLoaded = rig({ items })
    await notLoaded.sync.trySnapshot(true)
    assert.equal(notLoaded.server.puts.length, 0)

    const already = rig({ items, server: { version: 3, keys: ['feedback:a'] } })
    await already.sync.load()
    await already.sync.trySnapshot(true)
    assert.equal(already.server.puts.length, 0)

    const empty = rig({ items: [] })
    await empty.sync.load()
    await empty.sync.trySnapshot(true)
    assert.equal(empty.server.puts.length, 0)
    assert.equal(empty.sync.active, false)
  })

  it('按旧规则排一次写上去（版本 0 → 1），之后启用手动顺序', async () => {
    const r = rig({ items })
    await r.sync.load()
    await r.sync.trySnapshot(true)
    // 同一天：按初次创建时间倒序 → c, b, a
    assert.deepEqual(r.server.puts, [{ base: 0, keys: ['feedback:c', 'feedback:b', 'feedback:a'] }])
    assert.equal(r.sync.active, true)
    assert.equal(r.sync.version, 1)
    assert.deepEqual(r.sync.keys, ['feedback:c', 'feedback:b', 'feedback:a'])
  })

  it('快照把已归档的条目也算进去（它们回来时要有位置）', async () => {
    const r = rig({ items: [A, B, item('t1', '2026-11-04T09:00:00Z', 'task')] })
    await r.sync.load()
    await r.sync.trySnapshot(true)
    assert.equal(r.server.puts[0].keys.length, 3)
    assert.ok(r.server.puts[0].keys.includes('task:t1'))
  })

  it('同时调用只发一次', async () => {
    const r = rig({ items })
    await r.sync.load()
    await Promise.all([r.sync.trySnapshot(true), r.sync.trySnapshot(true)])
    assert.equal(r.server.puts.length, 1)
  })

  it('别的设备抢先快照（409）：采用它的，不再重写', async () => {
    const r = rig({ items })
    await r.sync.load() // 读到版本 0
    r.server.version = 1 // 此后别的设备写了
    r.server.keys = ['feedback:a', 'feedback:b', 'feedback:c']
    await r.sync.trySnapshot(true)
    assert.equal(r.server.puts.length, 1)
    assert.equal(r.sync.version, 1)
    assert.deepEqual(r.sync.keys, ['feedback:a', 'feedback:b', 'feedback:c'])
  })

  it('失败不打扰用户、继续用旧规则；稍后重试成功', async () => {
    const r = rig({ items })
    await r.sync.load()
    r.server.failPuts = 1
    await r.sync.trySnapshot(true)
    assert.equal(r.sync.active, false)
    assert.deepEqual(r.errors, [])
    assert.deepEqual(r.timers.delays(), [2000])
    r.timers.fire()
    await settle()
    assert.equal(r.sync.active, true)
    assert.equal(r.server.puts.length, 2)
  })
})

// ───────────────────────── 移动与写回 ─────────────────────────

describe('move', () => {
  const items = [A, B, C]
  const start = { version: 1, keys: ['feedback:c', 'feedback:b', 'feedback:a'] }

  it('手动顺序没生效：什么都不做', () => {
    const r = rig({ items })
    assert.equal(r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' }), false)
    assert.equal(r.timers.pending, 0)
  })

  it('没有实际变化（放回原位）：不排写回', async () => {
    const r = rig({ items, server: start })
    await r.sync.load()
    assert.equal(r.sync.move({ key: 'feedback:c', anchor: 'feedback:b', where: 'before' }), false)
    assert.equal(r.timers.pending, 0)
  })

  it('乐观生效，防抖后带着 base_version 写回，成功后摘掉 pending', async () => {
    const r = rig({ items, server: start })
    await r.sync.load()
    assert.equal(r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' }), true)
    assert.deepEqual(r.sync.keys, ['feedback:a', 'feedback:c', 'feedback:b'])
    assert.equal(r.sync.hasPending, true)
    assert.equal(r.server.puts.length, 0) // 防抖期间不发

    r.timers.fire()
    await settle()
    assert.deepEqual(r.server.puts, [{ base: 1, keys: ['feedback:a', 'feedback:c', 'feedback:b'] }])
    assert.equal(r.sync.version, 2)
    assert.equal(r.sync.hasPending, false)
    assert.equal(r.sync.unsynced, false)
    assert.deepEqual(JSON.parse(r.storage.getItem(SIDEBAR_ORDER_CACHE_KEY)!), { version: 2, keys: ['feedback:a', 'feedback:c', 'feedback:b'] })
  })

  it('防抖窗口内的连续移动合并成一次写回', async () => {
    const r = rig({ items, server: start })
    await r.sync.load()
    r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' })
    r.sync.move({ key: 'feedback:b', anchor: null, where: 'before' })
    assert.equal(r.timers.pending, 1, '后一次移动应重置同一个防抖定时器')
    r.timers.fire()
    await settle()
    assert.equal(r.server.puts.length, 1)
    assert.deepEqual(r.server.puts[0].keys, ['feedback:b', 'feedback:a', 'feedback:c'])
    assert.equal(r.sync.version, 2)
  })

  it('写回在途期间的新移动：已体现在 keys 里、不被响应盖掉，并紧接着再写一次', async () => {
    const r = rig({ items, server: start })
    await r.sync.load()
    r.server.hold = true
    r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' }) // → a c b
    r.timers.fire()
    await settle()
    assert.equal(r.server.held, 1)

    r.sync.move({ key: 'feedback:b', anchor: null, where: 'before' }) // 在途期间 → b a c
    assert.deepEqual(r.sync.keys, ['feedback:b', 'feedback:a', 'feedback:c'])
    r.server.hold = false
    r.server.release()
    await settle()
    // 第一次写回成功，但本地已经领先：保留本地的 keys，pending 里只剩第二个移动
    assert.deepEqual(r.sync.keys, ['feedback:b', 'feedback:a', 'feedback:c'])
    assert.equal(r.sync.version, 2)
    assert.equal(r.sync.hasPending, true)

    r.timers.fire() // 紧接着的第二次写回
    await settle()
    assert.deepEqual(r.server.puts.map(p => p.base), [1, 2])
    assert.deepEqual(r.server.keys, ['feedback:b', 'feedback:a', 'feedback:c'])
    assert.equal(r.sync.hasPending, false)
  })

  it('新条目被固定下来：写回的键表里有它，并且保留当前看不见的键', async () => {
    const fresh = item('n', '2026-11-04T13:00:00Z')
    const r = rig({ items: [A, B, C, fresh], server: { version: 1, keys: ['feedback:c', 'feedback:gone', 'feedback:b', 'feedback:a'] } })
    await r.sync.load()
    // 完整顺序 = n（新）+ c, gone, b, a；把 a 移到 c 之前
    r.sync.move({ key: 'feedback:a', anchor: 'feedback:c', where: 'before' })
    await r.sync.flush()
    assert.deepEqual(r.server.puts[0].keys, ['feedback:n', 'feedback:a', 'feedback:c', 'feedback:gone', 'feedback:b'])
  })

  it('flush 跳过防抖立刻写回', async () => {
    const r = rig({ items, server: start })
    await r.sync.load()
    r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' })
    await r.sync.flush()
    assert.equal(r.server.puts.length, 1)
    assert.equal(r.timers.pending, 0)
  })
})

// ───────────────────────── 409 重放 ─────────────────────────

describe('409 重放', () => {
  const items = [A, B, C]

  it('服务器上有别的设备做的移动：在它最新的键表上重做本地的移动，两边都不丢', async () => {
    const r = rig({ items, server: { version: 1, keys: ['feedback:c', 'feedback:b', 'feedback:a'] } })
    await r.sync.load()
    // 别的设备把 b 移到最上面（版本 2）
    r.server.version = 2
    r.server.keys = ['feedback:b', 'feedback:c', 'feedback:a']
    // 本机把 a 移到最上面
    r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' })
    await r.sync.flush()
    assert.deepEqual(r.server.puts.map(p => p.base), [1, 2])
    assert.deepEqual(r.server.keys, ['feedback:a', 'feedback:b', 'feedback:c'])
    assert.equal(r.sync.version, 3)
    assert.equal(r.sync.hasPending, false)
    assert.deepEqual(r.errors, [])
  })

  it('一直追不上：放弃本地的移动，采用服务器上的，并提示一次', async () => {
    const r = rig({ items, maxReplays: 2, server: { version: 1, keys: ['feedback:c', 'feedback:b', 'feedback:a'] } })
    await r.sync.load()
    // 每次 put 之前服务器都已经被别人推进了一个版本
    const realPut = r.server.api.put
    let bump = 1
    r.server.api.put = async (base, keys) => {
      r.server.version += bump
      r.server.keys = ['feedback:b', 'feedback:c', 'feedback:a']
      return realPut(base, keys)
    }
    r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' })
    await r.sync.flush()
    assert.equal(r.server.puts.length, 3) // 首次 + 2 次重放
    assert.equal(r.sync.hasPending, false)
    assert.deepEqual(r.sync.keys, ['feedback:b', 'feedback:c', 'feedback:a'])
    assert.equal(r.sync.version, r.server.version)
    assert.equal(r.errors.length, 1)
    assert.match(r.errors[0], /没有保存/)
  })
})

// ───────────────────────── 失败与重试 ─────────────────────────

describe('写回失败', () => {
  const items = [A, B, C]
  const start = { version: 1, keys: ['feedback:c', 'feedback:b', 'feedback:a'] }

  it('保留乐观的顺序、标记未同步、只提示一次；到点重试成功后清除', async () => {
    const r = rig({ items, server: start })
    await r.sync.load()
    r.server.failPuts = 1
    r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' })
    await r.sync.flush()
    assert.equal(r.sync.unsynced, true)
    assert.deepEqual(r.sync.keys, ['feedback:a', 'feedback:c', 'feedback:b'], '失败时界面上的顺序不回退')
    assert.equal(r.errors.length, 1)
    assert.match(r.errors[0], /保存侧栏顺序失败/)
    assert.deepEqual(r.timers.delays(), [2000])

    r.timers.fire()
    await settle()
    assert.equal(r.sync.unsynced, false)
    assert.equal(r.sync.hasPending, false)
    assert.deepEqual(r.server.keys, ['feedback:a', 'feedback:c', 'feedback:b'])
    assert.equal(r.errors.length, 1, '重试期间不重复提示')
  })

  it('重试次数用完后保持未同步；下一次移动重新触发写回', async () => {
    const r = rig({ items, server: start })
    await r.sync.load()
    r.server.failPuts = 99
    r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' })
    await r.sync.flush()
    for (const expected of [5000, 15000]) {
      r.timers.fire()
      await settle()
      assert.deepEqual(r.timers.delays(), [expected])
    }
    r.timers.fire()
    await settle()
    assert.equal(r.timers.pending, 0, '三次重试用完，不再排')
    assert.equal(r.sync.unsynced, true)

    r.server.failPuts = 0
    r.sync.move({ key: 'feedback:b', anchor: null, where: 'before' })
    r.timers.fire()
    await settle()
    assert.equal(r.sync.unsynced, false)
    assert.equal(r.sync.hasPending, false)
    assert.deepEqual(r.server.keys, ['feedback:b', 'feedback:a', 'feedback:c'])
  })

  it('失败提示的措辞：网络不通说清楚现状、服务器给了原因就用它、只有状态码就写状态码', async () => {
    const cases: Array<{ err: unknown; want: RegExp }> = [
      { err: Object.assign(new Error('Network Error'), { isAxiosError: true }), want: /连不上服务器，顺序已在本机生效，会自动重试/ },
      { err: Object.assign(new Error('Request failed'), { isAxiosError: true, response: { status: 500, data: { error: '保存侧栏顺序失败' } } }), want: /保存侧栏顺序失败：保存侧栏顺序失败$/ },
      { err: Object.assign(new Error('Request failed'), { isAxiosError: true, response: { status: 502, data: {} } }), want: /服务器返回 502/ },
      { err: new Error('boom'), want: /boom/ },
    ]
    for (const { err, want } of cases) {
      const r = rig({ items, server: start })
      await r.sync.load()
      r.server.api.put = async () => {
        throw err
      }
      r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' })
      await r.sync.flush()
      assert.equal(r.errors.length, 1)
      assert.match(r.errors[0], want)
      assert.doesNotMatch(r.errors[0], /Network Error/, '不转述 axios 的英文原话')
    }
  })

  it('有未保存的移动时，读取不会把它盖掉', async () => {
    const r = rig({ items, server: start })
    await r.sync.load()
    r.server.failPuts = 1
    r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' })
    await r.sync.flush()
    assert.equal(r.sync.hasPending, true)
    await r.sync.load() // 比如 SSE 重连后的补取
    assert.deepEqual(r.sync.keys, ['feedback:a', 'feedback:c', 'feedback:b'])
  })
})

// ───────────────────────── 实时事件 ─────────────────────────

describe('onServerEvent', () => {
  it('版本不比本地新（自己写回的回声）直接忽略，不读服务器', async () => {
    const r = rig({ server: { version: 3, keys: ['feedback:a'] } })
    await r.sync.load()
    const before = r.server.gets
    r.sync.onServerEvent(3)
    r.sync.onServerEvent(2)
    assert.equal(r.timers.pending, 0)
    assert.equal(r.server.gets, before)
  })

  it('更新的版本：合并片刻后读一次，采用', async () => {
    const r = rig({ server: { version: 1, keys: ['feedback:a'] } })
    await r.sync.load()
    r.server.version = 2
    r.server.keys = ['feedback:b', 'feedback:a']
    const before = r.server.gets
    r.sync.onServerEvent(2)
    r.sync.onServerEvent(2)
    r.sync.onServerEvent(undefined)
    assert.equal(r.timers.pending, 1, '连发的事件合并成一次读取')
    r.timers.fire()
    await settle()
    assert.equal(r.server.gets, before + 1)
    assert.equal(r.sync.version, 2)
    assert.deepEqual(r.sync.keys, ['feedback:b', 'feedback:a'])
  })

  it('没带版本（旧事件 / 格式不明）也会重新读取一次', async () => {
    const r = rig({ server: { version: 1, keys: ['feedback:a'] } })
    await r.sync.load()
    r.sync.onServerEvent(undefined)
    assert.equal(r.timers.pending, 1)
  })

  it('等待读取期间本地已经追上了事件里的版本：到点不再多读一次', async () => {
    const r = rig({ server: { version: 1, keys: ['feedback:a'] } })
    await r.sync.load()
    r.server.version = 2
    r.server.keys = ['feedback:b', 'feedback:a']
    r.sync.onServerEvent(2)
    assert.equal(r.timers.pending, 1)
    await r.sync.load() // 这期间另一次读取（比如实时流重连后的补取）已经采用了版本 2
    assert.equal(r.sync.version, 2)
    const before = r.server.gets
    r.timers.fire()
    await settle()
    assert.equal(r.server.gets, before, '版本已经追上：到点不再多读')
    assert.deepEqual(r.sync.keys, ['feedback:b', 'feedback:a'])
  })

  it('等待期间混进一个没带版本的事件：即使版本已经追上，到点也照读一次', async () => {
    const r = rig({ server: { version: 1, keys: ['feedback:a'] } })
    await r.sync.load()
    r.server.version = 2
    r.sync.onServerEvent(2)
    r.sync.onServerEvent(undefined)
    await r.sync.load()
    assert.equal(r.sync.version, 2)
    const before = r.server.gets
    r.timers.fire()
    await settle()
    assert.equal(r.server.gets, before + 1, '没带版本的事件无法判断是否已追上：照读')
  })

  it('连发的事件取最大的版本：本地只追到较小的那个时，到点仍要读', async () => {
    const r = rig({ server: { version: 1, keys: ['feedback:a'] } })
    await r.sync.load()
    r.sync.onServerEvent(3)
    r.sync.onServerEvent(2)
    r.server.version = 2
    await r.sync.load() // 等待期间本地追到了 2，3 还没到手
    assert.equal(r.sync.version, 2)
    r.server.version = 3
    const before = r.server.gets
    r.timers.fire()
    await settle()
    assert.equal(r.server.gets, before + 1)
    assert.equal(r.sync.version, 3)
  })

  it('本机有未保存的移动时，别处的更新不会盖掉它（写回时用 409 对账）', async () => {
    const items = [A, B, C]
    const r = rig({ items, server: { version: 1, keys: ['feedback:c', 'feedback:b', 'feedback:a'] } })
    await r.sync.load()
    r.server.hold = true
    r.sync.move({ key: 'feedback:a', anchor: null, where: 'before' })
    r.timers.fire() // put 在途
    await settle()
    // 别的设备同时写了一版
    r.server.version = 2
    r.server.keys = ['feedback:b', 'feedback:c', 'feedback:a']
    r.sync.onServerEvent(2)
    r.timers.fire() // 触发读取
    await settle()
    assert.deepEqual(r.sync.keys, ['feedback:a', 'feedback:c', 'feedback:b'], '在途写回期间不采用读取结果')
    r.server.hold = false
    r.server.release() // 第一次 put 带着版本 1，服务器已是 2 → 409
    await settle()
    r.timers.fire()
    await settle()
    // 重放：在服务器的 b c a 上把 a 移到最上 → a b c
    assert.deepEqual(r.server.keys, ['feedback:a', 'feedback:b', 'feedback:c'])
    assert.equal(r.sync.hasPending, false)
  })
})
