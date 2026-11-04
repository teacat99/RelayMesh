import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { FeedbackSession } from '../api/types'
import {
  KEY_NOTICE_BADGE_TEXT,
  isAckedKeyNotice,
  isKeyNotice,
  isUnackedKeyNotice,
  keyNoticeAckedText,
  keyNoticeBarText,
  keyNoticeCountOf,
  keyNoticeEntryKey,
  mergeKeyNoticeCounts,
  patchKeyNoticeCount,
  unackedKeyNotices,
  type KeyNoticeCounts,
} from './keyNotice'

function sess(over: Partial<FeedbackSession> & { session_id: string }): FeedbackSession {
  return { summary: 's', status: 'completed', created_at: '2026-10-27T10:00:00Z', updated_at: '2026-10-27T10:00:00Z', ...over }
}

describe('重点通知的判定（#275）', () => {
  it('只有 kind = notice 且 notice_level = key 才是重点通知', () => {
    assert.equal(isKeyNotice({ kind: 'notice', notice_level: 'key' }), true)
    assert.equal(isKeyNotice({ kind: 'notice' }), false, '普通通知')
    assert.equal(isKeyNotice({ notice_level: 'key' }), false, '常规汇报不会是重点（即使字段异常地带着）')
    assert.equal(isKeyNotice({}), false)
    assert.equal(isKeyNotice(null), false)
    assert.equal(isKeyNotice(undefined), false)
  })

  it('待确认 = 重点 + 没有 acked_at + 工作流没归档', () => {
    const base = { kind: 'notice', notice_level: 'key', status: 'completed' } as const
    assert.equal(isUnackedKeyNotice(base), true)
    assert.equal(isUnackedKeyNotice({ ...base, acked_at: '2026-10-27T10:05:00Z' }), false, '确认过了')
    assert.equal(isUnackedKeyNotice({ ...base, status: 'archived' }), false, '归档的不再催')
    assert.equal(isUnackedKeyNotice({ kind: 'notice', status: 'completed' }), false, '普通通知')
    assert.equal(isUnackedKeyNotice(null), false)
    assert.equal(isAckedKeyNotice({ ...base, acked_at: '2026-10-27T10:05:00Z' }), true)
    assert.equal(isAckedKeyNotice(base), false)
    assert.equal(isAckedKeyNotice({ kind: 'notice', status: 'completed', acked_at: '2026-10-27T10:05:00Z' }), false, '普通通知没有「确认」')
  })

  it('待确认的挑出来按发布时间从早到晚，不改传入的数组', () => {
    const list = [
      sess({ session_id: 'c', kind: 'notice', notice_level: 'key', created_at: '2026-10-27T12:00:00Z' }),
      sess({ session_id: 'plain', kind: 'notice', created_at: '2026-10-27T09:00:00Z' }),
      sess({ session_id: 'a', kind: 'notice', notice_level: 'key', created_at: '2026-10-27T10:00:00Z' }),
      sess({ session_id: 'done', kind: 'notice', notice_level: 'key', acked_at: '2026-10-27T10:30:00Z', created_at: '2026-10-27T08:00:00Z' }),
      sess({ session_id: 'b', kind: 'notice', notice_level: 'key', created_at: '2026-10-27T11:00:00Z' }),
    ]
    const snapshot = list.map(s => s.session_id)
    assert.deepEqual(unackedKeyNotices(list).map(s => s.session_id), ['a', 'b', 'c'])
    assert.deepEqual(list.map(s => s.session_id), snapshot)
    assert.deepEqual(unackedKeyNotices([]), [])
    assert.deepEqual(unackedKeyNotices(null), [])
    assert.deepEqual(unackedKeyNotices(undefined), [])
  })

  it('时间解析不了的排最前，不抛错', () => {
    const list = [
      sess({ session_id: 'ok', kind: 'notice', notice_level: 'key', created_at: '2026-10-27T10:00:00Z' }),
      sess({ session_id: 'bad', kind: 'notice', notice_level: 'key', created_at: 'not-a-time' }),
    ]
    assert.deepEqual(unackedKeyNotices(list).map(s => s.session_id), ['bad', 'ok'])
  })
})

describe('重点通知的文字（#275）', () => {
  it('徽标、摘要条、已确认、条目键', () => {
    assert.equal(KEY_NOTICE_BADGE_TEXT, '重点')
    assert.equal(keyNoticeBarText(3), '3 条重点通知待确认')
    assert.equal(keyNoticeBarText(1), '1 条重点通知待确认')
    assert.equal(keyNoticeBarText(-2), '0 条重点通知待确认')
    assert.equal(keyNoticeBarText(2.9), '2 条重点通知待确认')
    assert.equal(keyNoticeAckedText('10:32'), '已确认 · 10:32')
    assert.equal(keyNoticeAckedText('  '), '已确认')
    assert.equal(keyNoticeEntryKey('sess-abc'), 'notice-sess-abc', '必须与 PreviewMessageList 里拼条目的键一致')
  })
})

describe('侧栏的待确认条数（按工作流存，#275）', () => {
  it('从会话行并进来：没带的行跳过，带 0 也要记下（前端据此清掉徽标）', () => {
    const next = mergeKeyNoticeCounts({}, [
      { workflow_id: 'wf-a', unacked_key_notices: 2 },
      { workflow_id: 'wf-a', unacked_key_notices: 9 }, // 同一批里同一个工作流只认第一行
      { workflow_id: 'wf-b', unacked_key_notices: 0 },
      { workflow_id: 'wf-c' }, // 旧服务端 / 聚合失败
      { unacked_key_notices: 5 }, // 没有工作流编号
      { workflow_id: 'wf-d', unacked_key_notices: -1 },
      { workflow_id: 'wf-e', unacked_key_notices: Number.NaN },
    ], 1000)
    assert.deepEqual(next, { 'wf-a': { count: 2, patchedAt: 0 }, 'wf-b': { count: 0, patchedAt: 0 } })
  })

  it('没有变化返回 null（调用方不必替换响应式对象）；有变化不改旧对象', () => {
    const prev: KeyNoticeCounts = { 'wf-a': { count: 2, patchedAt: 0 } }
    assert.equal(mergeKeyNoticeCounts(prev, [{ workflow_id: 'wf-a', unacked_key_notices: 2 }], 1), null)
    assert.equal(mergeKeyNoticeCounts(prev, [], 1), null)
    const next = mergeKeyNoticeCounts(prev, [{ workflow_id: 'wf-a', unacked_key_notices: 1 }], 1)
    assert.deepEqual(next, { 'wf-a': { count: 1, patchedAt: 0 } })
    assert.deepEqual(prev, { 'wf-a': { count: 2, patchedAt: 0 } })
  })

  it('请求在途期间事件已经校准过的数，以事件为准（旧快照不能把它打回去）', () => {
    const prev = patchKeyNoticeCount({}, 'wf-a', 0, 5000) // 事件在 5000 时刻说「已清零」
    // 请求是 4000 时刻发出的，它的快照还说 3 条
    assert.equal(mergeKeyNoticeCounts(prev, [{ workflow_id: 'wf-a', unacked_key_notices: 3 }], 4000), null)
    // 请求是事件之后才发出的：以服务端为准
    const later = mergeKeyNoticeCounts(prev, [{ workflow_id: 'wf-a', unacked_key_notices: 3 }], 6000)
    assert.deepEqual(later, { 'wf-a': { count: 3, patchedAt: 0 } })
  })

  it('事件 / 确认接口带来的数直接覆盖，取整并不小于 0；工作流编号为空或数不是有限数时不改', () => {
    const base: KeyNoticeCounts = { 'wf-a': { count: 4, patchedAt: 0 } }
    assert.deepEqual(patchKeyNoticeCount(base, 'wf-a', 1, 77), { 'wf-a': { count: 1, patchedAt: 77 } })
    assert.deepEqual(patchKeyNoticeCount(base, 'wf-b', 2.7, 77)['wf-b'], { count: 2, patchedAt: 77 })
    assert.equal(patchKeyNoticeCount(base, 'wf-a', -3, 77)['wf-a'].count, 0)
    assert.equal(patchKeyNoticeCount(base, '', 1, 77), base)
    assert.equal(patchKeyNoticeCount(base, 'wf-a', Number.NaN, 77), base)
    assert.deepEqual(base, { 'wf-a': { count: 4, patchedAt: 0 } }, '不改传入的对象')
  })

  it('取某个工作流的条数：没有记录 / 没有工作流编号按 0', () => {
    const counts: KeyNoticeCounts = { 'wf-a': { count: 3, patchedAt: 0 } }
    assert.equal(keyNoticeCountOf(counts, 'wf-a'), 3)
    assert.equal(keyNoticeCountOf(counts, 'wf-x'), 0)
    assert.equal(keyNoticeCountOf(counts, undefined), 0)
    assert.equal(keyNoticeCountOf(counts, ''), 0)
  })
})
