// 运行：pnpm --dir frontend run test:unit
// 发送队列的两条流程（#345）：提交（先落盘再清空再发，收下才移除，没收下先放回再移除）与页面重开后的恢复。
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { DraftStorage } from './localDraft'
import { OUTBOX_STALE_MS, outboxList, type OutboxImage } from './sendOutbox'
import { recoverOutbox, sendWithOutbox, type RestoredContent } from './sendOutboxFlow'

class MemStorage implements DraftStorage {
  private m = new Map<string, string>()
  get length() {
    return this.m.size
  }
  key(i: number) {
    return [...this.m.keys()][i] ?? null
  }
  getItem(k: string) {
    return this.m.get(k) ?? null
  }
  setItem(k: string, v: string) {
    this.m.set(k, v)
  }
  removeItem(k: string) {
    this.m.delete(k)
  }
}

const NOW = 1_800_000_000_000
const img = (n: number): OutboxImage => ({ data: 'x'.repeat(n), format: 'png' }) as OutboxImage
const input = (over: Partial<{ workflowId: string; text: string; presets: string[]; images: OutboxImage[] }> = {}) => ({
  workflowId: 'wf-a',
  text: '还没发出去的话',
  presets: ['继续'],
  images: [] as OutboxImage[],
  ...over,
})
const env = (store: MemStorage | null, owner = 'page-1', now = () => NOW) => ({ store, owner, now })

describe('sendWithOutbox：一次提交', () => {
  test('顺序：先落盘 → beforeSend（清空输入区）→ 发请求；服务器收下后队列里没有了', async () => {
    const s = new MemStorage()
    const steps: string[] = []
    const out = await sendWithOutbox(env(s), input(), {
      beforeSend: () => steps.push(`reset 队列=${outboxList(s, NOW).length}`),
      send: async accepted => {
        steps.push(`send 队列=${outboxList(s, NOW).length}`)
        accepted()
        steps.push(`ack 队列=${outboxList(s, NOW).length}`)
        return 42
      },
      restore: () => {
        steps.push('restore')
        return true
      },
    })
    assert.deepEqual(steps, ['reset 队列=1', 'send 队列=1', 'ack 队列=0'])
    assert.deepEqual(out, { status: 'sent', value: 42 })
    assert.equal(outboxList(s, NOW).length, 0)
  })

  test('send 返回但没人调 onAccepted：返回时仍然移除（兜底）', async () => {
    const s = new MemStorage()
    const out = await sendWithOutbox(env(s), input(), { send: async () => 'ok', restore: () => true })
    assert.equal(out.status, 'sent')
    assert.equal(outboxList(s, NOW).length, 0)
  })

  test('请求失败：用原始输入（含图片）放回输入框，放回去之后才移除队列里的备份', async () => {
    const s = new MemStorage()
    const images = [img(5), img(7)]
    let seen: RestoredContent | null = null
    let queueDuringRestore = -1
    const out = await sendWithOutbox(env(s), input({ text: '  原始 ', presets: ['甲', '乙'], images }), {
      send: async () => {
        throw new Error('network')
      },
      restore: c => {
        seen = c
        queueDuringRestore = outboxList(s, NOW).length
        return true
      },
    })
    assert.equal(out.status, 'failed')
    assert.equal((out as { restored: boolean }).restored, true)
    assert.equal(queueDuringRestore, 1, '放回输入框的那一刻备份还在')
    assert.equal(outboxList(s, NOW).length, 0, '放回去之后备份才移除')
    assert.deepEqual(seen, { workflowId: 'wf-a', text: '  原始 ', presets: ['甲', '乙'], images })
    assert.equal((seen as unknown as RestoredContent).images[1].data, 'x'.repeat(7), '图片正文完整放回（内存里的，不受队列的图片预算限制）')
  })

  test('放回的图片不带传输用的引用字段（draft_key 等）', async () => {
    let seen: RestoredContent | null = null
    const withRef = { data: 'abc', key: 'k', draft_key: 'k', draft_workflow_id: 'wf-a' } as OutboxImage
    await sendWithOutbox(env(new MemStorage()), input({ images: [withRef] }), {
      send: async () => {
        throw new Error('x')
      },
      restore: c => {
        seen = c
        return true
      },
    })
    const back = (seen as unknown as RestoredContent).images[0] as Record<string, unknown>
    assert.equal(back.draft_key, undefined)
    assert.equal(back.draft_workflow_id, undefined)
    assert.equal(back.key, 'k')
    assert.equal(back.data, 'abc')
    assert.equal((withRef as Record<string, unknown>).draft_key, 'k', '不改动调用方手里的原对象')
  })

  test('服务器已收下、之后的本地环节才出错：当作已送达，绝不放回输入框', async () => {
    const s = new MemStorage()
    let restored = 0
    const out = await sendWithOutbox(env(s), input(), {
      send: async accepted => {
        accepted()
        throw new Error('补丁时炸了')
      },
      restore: () => {
        restored++
        return true
      },
    })
    assert.equal(out.status, 'accepted')
    assert.equal(restored, 0)
    assert.equal(outboxList(s, NOW).length, 0)
  })

  test('放不回输入框（输入区已切到别的工作流）：备份留在队列里并标记失败，自己页面也能立刻认领', async () => {
    const s = new MemStorage()
    const out = await sendWithOutbox(env(s, 'page-1'), input(), {
      send: async () => {
        throw new Error('503')
      },
      restore: () => false,
    })
    assert.deepEqual({ status: out.status, restored: (out as { restored: boolean }).restored }, { status: 'failed', restored: false })
    const list = outboxList(s, NOW)
    assert.equal(list.length, 1)
    assert.equal(list[0].failed, true)
    // 自己页面里的条目平时不算中断，但标了失败的立刻认领（用户一回到那个工作流就放回去）
    const back: RestoredContent[] = []
    const r = recoverOutbox({ ...env(s, 'page-1'), restore: c => (back.push(c), true) }, 'wf-a')
    assert.equal(r.restored.length, 1)
    assert.equal(back[0].text, '还没发出去的话')
    assert.equal(outboxList(s, NOW).length, 0)
  })

  test('放回时抛异常：按没放回处理，备份不丢', async () => {
    const s = new MemStorage()
    const out = await sendWithOutbox(env(s), input(), {
      send: async () => {
        throw new Error('x')
      },
      restore: () => {
        throw new Error('输入区已卸载')
      },
    })
    assert.equal((out as { restored: boolean }).restored, false)
    assert.equal(outboxList(s, NOW)[0]?.failed, true)
  })

  test('清空输入区（beforeSend）本身出错：同样算失败并放回，不会既清空又没发', async () => {
    const s = new MemStorage()
    let sent = 0
    let restored = 0
    const out = await sendWithOutbox(env(s), input(), {
      beforeSend: () => {
        throw new Error('reset 炸了')
      },
      send: async () => {
        sent++
        return 1
      },
      restore: () => {
        restored++
        return true
      },
    })
    assert.equal(out.status, 'failed')
    assert.equal(sent, 0)
    assert.equal(restored, 1)
    assert.equal(outboxList(s, NOW).length, 0)
  })

  test('本机存储不可用：提交照常，失败时仍能从内存放回', async () => {
    let seen: RestoredContent | null = null
    const ok = await sendWithOutbox(env(null), input(), { send: async () => 7, restore: () => true })
    assert.deepEqual(ok, { status: 'sent', value: 7 })
    const bad = await sendWithOutbox(env(null), input({ images: [img(3)] }), {
      send: async () => {
        throw new Error('x')
      },
      restore: c => {
        seen = c
        return true
      },
    })
    assert.equal(bad.status, 'failed')
    assert.equal((seen as unknown as RestoredContent).images.length, 1)
  })
})

describe('recoverOutbox：页面重开后的恢复', () => {
  // 上一个页面提交到一半死了：留下一条 owner=page-old 的条目
  async function leaveInterrupted(s: MemStorage, over: Partial<ReturnType<typeof input>> = {}, at = NOW) {
    void sendWithOutbox(env(s, 'page-old', () => at), input(over), { send: () => new Promise<never>(() => {}), restore: () => true })
    await Promise.resolve()
  }

  test('别的页面留下的、过了 45 秒的条目放回输入框并移除；没到点的留着并给出再看一次的时间', async () => {
    const s = new MemStorage()
    await leaveInterrupted(s, { text: '老的' }, NOW - 60_000)
    await leaveInterrupted(s, { text: '新的' }, NOW - 10_000)
    const got: string[] = []
    const r = recoverOutbox({ ...env(s, 'page-new'), restore: c => (got.push(c.text), true) })
    assert.deepEqual(got, ['老的'])
    assert.equal(r.restored.length, 1)
    assert.deepEqual(outboxList(s, NOW).map(e => e.text), ['新的'])
    assert.equal(r.nextCheckIn, OUTBOX_STALE_MS - 10_000)
  })

  test('自己页面里还在途的条目不会被认领', async () => {
    const s = new MemStorage()
    await leaveInterrupted(s, { text: '在途' }, NOW - 10 * 60_000)
    const r = recoverOutbox({ ...env(s, 'page-old'), restore: () => true })
    assert.equal(r.restored.length, 0)
    assert.equal(outboxList(s, NOW).length, 1)
  })

  test('输入区没绑定这个工作流（restore 返回 false）：条目留着，下次再试', async () => {
    const s = new MemStorage()
    await leaveInterrupted(s, { workflowId: 'wf-b', text: '别的会话的' }, NOW - 120_000)
    const r1 = recoverOutbox({ ...env(s, 'page-new'), restore: () => false })
    assert.equal(r1.restored.length, 0)
    assert.equal(outboxList(s, NOW).length, 1)
    const r2 = recoverOutbox({ ...env(s, 'page-new'), restore: () => true }, 'wf-b')
    assert.equal(r2.restored.length, 1)
    assert.equal(outboxList(s, NOW).length, 0)
  })

  test('传了 workflowId 只处理那个工作流；多条按提交先后放回；图片没能保留的张数汇总', async () => {
    const s = new MemStorage()
    await leaveInterrupted(s, { workflowId: 'wf-a', text: 'A1', images: [{ url: 'u' } as OutboxImage] }, NOW - 200_000)
    await leaveInterrupted(s, { workflowId: 'wf-a', text: 'A2' }, NOW - 100_000)
    await leaveInterrupted(s, { workflowId: 'wf-b', text: 'B1' }, NOW - 150_000)
    const order: string[] = []
    const r = recoverOutbox({ ...env(s, 'page-new'), restore: c => (order.push(c.text), true) }, 'wf-a')
    assert.deepEqual(order, ['A1', 'A2'])
    assert.equal(r.droppedImages, 1)
    assert.deepEqual(outboxList(s, NOW).map(e => e.text), ['B1'])
  })

  test('放回时抛异常的条目留在队列里，不影响其余条目', async () => {
    const s = new MemStorage()
    await leaveInterrupted(s, { text: 'bad' }, NOW - 200_000)
    await leaveInterrupted(s, { text: 'good' }, NOW - 100_000)
    const r = recoverOutbox({
      ...env(s, 'page-new'),
      restore: c => {
        if (c.text === 'bad') throw new Error('boom')
        return true
      },
    })
    assert.deepEqual(r.restored.map(c => c.text), ['good'])
    assert.deepEqual(outboxList(s, NOW).map(e => e.text), ['bad'])
  })

  test('存储不可用：什么都不做、不抛异常', () => {
    const r = recoverOutbox({ ...env(null), restore: () => true })
    assert.deepEqual(r, { restored: [], droppedImages: 0, nextCheckIn: null })
  })
})
