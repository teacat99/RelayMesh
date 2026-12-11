// 运行：pnpm --dir frontend run test:unit
// 状态芯片读的缓存（#412）：整表 / 单个工作流的取数还在路上时来了 agent_state 事件，
// 那次取数是在事件之前发出的，回来的是旧数据，不能把事件刚改好的状态盖回去（盖回去就要等下一个事件或 60 秒保鲜期才纠正，
// 表现是芯片卡在「空闲」——e2e session-quick-run 第 9 步偶发失败就是这个样子）。
import assert from 'node:assert/strict'
import { afterEach, beforeEach, describe, it, mock } from 'node:test'
import { createPinia, setActivePinia } from 'pinia'
import type { AgentIdentity, AgentSession, AgentStateEvent } from '../lib/agentState'

// 这是第一个要加载真实 api/client 链的单测：api/client 在模块加载时就读 localStorage（取令牌），Node 里没有。
// 所以先装一个内存版，再用动态 import 加载 store（静态 import 会被提升到前面，来不及装桩）。
{
  const g = globalThis as unknown as { localStorage?: Storage }
  if (!g.localStorage) {
    const mem = new Map<string, string>()
    g.localStorage = {
      getItem: (k: string) => mem.get(k) ?? null,
      setItem: (k: string, v: string) => void mem.set(k, String(v)),
      removeItem: (k: string) => void mem.delete(k),
      clear: () => mem.clear(),
      key: (i: number) => [...mem.keys()][i] ?? null,
      get length() {
        return mem.size
      },
    } as Storage
  }
}
const { agentStateApi } = await import('../api/agentState')
const { useAgentStateStore } = await import('./agentState')

const T0 = Date.UTC(2026, 11, 9, 12, 0, 0)
const iso = (offsetSec: number) => new Date(T0 + offsetSec * 1000).toISOString()

function sess(id: number, wf: string, extra: Partial<AgentSession> = {}): AgentSession {
  return {
    id,
    identity_id: 1,
    workflow_id: wf,
    conversation_id: `conv-${id}`,
    identity_label: 'app',
    host_name: 'h',
    project_directory: '/p/app',
    last_event_at: iso(id),
    state: 'idle',
    base_state: 'idle',
    since: iso(0),
    quiet_seconds: 0,
    waiting_you: false,
    stalled: false,
    stalled_soft: false,
    approval_suspected: false,
    approval_overdue: false,
    ...extra,
  }
}

const IDENTITY: AgentIdentity = {
  id: 1,
  credential_id: 1,
  host_name: 'h',
  project_directory: '/p/app',
  name: '',
  directory_name: 'app',
  label: 'app',
  label_degraded: false,
  first_seen_at: iso(0),
  last_seen_at: iso(1),
}

const ev = (wf: string, sessionId: number, state: string): AgentStateEvent => ({ workflow_id: wf, identity_id: 1, session_id: sessionId, state })

/** 一次「挂着的」取数：测试自己决定什么时候、拿什么数据回答。 */
function deferred<T>() {
  let resolve!: (v: T) => void
  const promise = new Promise<T>(r => (resolve = r))
  return { promise, resolve }
}

type ListSessions = typeof agentStateApi.listSessions
type ListIdentities = typeof agentStateApi.listIdentities

const api = agentStateApi as unknown as { listSessions: ListSessions; listIdentities: ListIdentities }
let savedSessions: ListSessions
let savedIdentities: ListIdentities

/** 把 listSessions 换成「每次调用都挂起，等测试回答」的版本；按调用顺序排在返回的数组里。 */
function queueSessions() {
  const pending: Array<{ query: Parameters<ListSessions>[0]; answer: (rows: AgentSession[]) => void }> = []
  api.listSessions = ((query?: Parameters<ListSessions>[0]) => {
    const d = deferred<AgentSession[]>()
    pending.push({ query, answer: d.resolve })
    return d.promise
  }) as ListSessions
  return pending
}

async function flush() {
  // 让已经 resolve 的 promise 链跑完（微任务）
  for (let i = 0; i < 6; i++) await Promise.resolve()
}

beforeEach(() => {
  savedSessions = api.listSessions
  savedIdentities = api.listIdentities
  api.listIdentities = (async () => [IDENTITY]) as ListIdentities
  mock.timers.enable({ apis: ['setTimeout'] })
  setActivePinia(createPinia())
})

afterEach(() => {
  mock.timers.reset()
  api.listSessions = savedSessions
  api.listIdentities = savedIdentities
})

describe('agentState store：取数在路上时来了事件（#412）', () => {
  it('整表取数发出之后来了事件：旧快照晚到，不能把事件改好的状态盖回去', async () => {
    const store = useAgentStateStore()
    const pending = queueSessions()

    // 先有一份基线：会话 1 空闲
    const first = store.refreshAll()
    await flush()
    pending[0].answer([sess(1, 'wf-a')])
    await first
    assert.equal(store.entryFor('wf-a').primary?.state, 'idle')

    // 又一次整表取数发出去了（服务端按「空闲」回答），还没回来
    const second = store.refreshAll()
    await flush()
    assert.equal(pending.length, 2)

    // 这时 hook 汇报了 prompt：事件就地把缓存改成工作中
    store.onServerEvent('agent_state', ev('wf-a', 1, 'working'))
    assert.equal(store.entryFor('wf-a').primary?.state, 'working', '事件应当立刻可见')

    // 那次在事件之前发出的整表取数现在才回来，带的是旧的「空闲」
    pending[1].answer([sess(1, 'wf-a')])
    await second
    assert.equal(store.entryFor('wf-a').primary?.state, 'working', '旧快照盖回了事件改好的状态')
  })

  it('整表取数在事件之后才发出：它是新数据，照常生效（不能因为改过就一直不认快照）', async () => {
    const store = useAgentStateStore()
    const pending = queueSessions()

    const first = store.refreshAll()
    await flush()
    pending[0].answer([sess(1, 'wf-a')])
    await first

    store.onServerEvent('agent_state', ev('wf-a', 1, 'working'))
    assert.equal(store.entryFor('wf-a').primary?.state, 'working')

    // 事件之后才发出的整表取数：服务端已经知道会话在工作，回答「working」并带上卡住标志
    const second = store.refreshAll()
    await flush()
    pending[1].answer([sess(1, 'wf-a', { state: 'working', base_state: 'working', stalled_soft: true, reason: 'quiet_soft' })])
    await second
    const picked = store.entryFor('wf-a').primary
    assert.equal(picked?.state, 'working')
    assert.equal(picked?.stalled_soft, true, '事件之后发出的快照应当生效，带来卡住标志')
  })

  it('没被事件碰过的工作流：旧快照照常生效', async () => {
    const store = useAgentStateStore()
    const pending = queueSessions()

    const first = store.refreshAll()
    await flush()
    pending[0].answer([sess(1, 'wf-a'), sess(2, 'wf-b')])
    await first

    const second = store.refreshAll()
    await flush()
    store.onServerEvent('agent_state', ev('wf-a', 1, 'working'))
    pending[1].answer([sess(1, 'wf-a'), sess(2, 'wf-b', { state: 'waiting_approval', base_state: 'waiting_approval' })])
    await second

    assert.equal(store.entryFor('wf-a').primary?.state, 'working', '被事件碰过的工作流保留事件的结果')
    assert.equal(store.entryFor('wf-b').primary?.state, 'waiting_approval', '没被碰过的工作流用快照')
  })

  it('单个工作流的取数发出之后来了事件：旧结果晚到同样不能盖回去', async () => {
    const store = useAgentStateStore()
    const pending = queueSessions()

    const first = store.refreshAll()
    await flush()
    pending[0].answer([sess(1, 'wf-a')])
    await first

    const one = store.refreshWorkflow('wf-a')
    await flush()
    assert.equal(pending.length, 2)
    assert.equal(pending[1].query?.workflow_id, 'wf-a')

    store.onServerEvent('agent_state', ev('wf-a', 1, 'working'))
    pending[1].answer([sess(1, 'wf-a')])
    await one
    assert.equal(store.entryFor('wf-a').primary?.state, 'working', '旧的单工作流结果盖回了事件改好的状态')
  })

  it('事件对不上任何会话（还没见过）：不算「改过」，快照照常带来这个会话', async () => {
    const store = useAgentStateStore()
    const pending = queueSessions()

    const first = store.refreshAll()
    await flush()
    pending[0].answer([sess(1, 'wf-a')])
    await first

    const second = store.refreshAll()
    await flush()
    // 会话 9 缓存里没有：patchEvent 返回 false，什么都没改
    store.onServerEvent('agent_state', ev('wf-a', 9, 'working'))
    pending[1].answer([sess(1, 'wf-a'), sess(9, 'wf-a', { state: 'working', base_state: 'working' })])
    await second
    const ids = [store.entryFor('wf-a').primary?.id]
    assert.deepEqual(ids, [9], '没见过的会话应当由快照补进来（它最近有动静，排在前面）')
  })
})
