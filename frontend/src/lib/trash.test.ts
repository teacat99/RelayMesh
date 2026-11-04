import { describe, test } from 'node:test'
import assert from 'node:assert/strict'
import type { GroupTrashGrant, GroupTrashItem, GroupTrashPreview, GroupTrashRestoreResult, TrashItem, TrashPreview } from '../api/trash'
import {
  canSubmitGroupTrash,
  canSubmitTrash,
  confirmNameMatches,
  daysLeftText,
  daysLeftTone,
  groupGrantLine,
  groupRestoreToastText,
  groupTrashEffectLines,
  groupTrashItemGrantNote,
  groupTrashItemName,
  groupTrashItemScopeText,
  groupTrashScopeText,
  groupTrashedToastText,
  mergeTrashEntries,
  restoreToastText,
  trashConfirmLabel,
  trashItemName,
  trashItemScopeText,
  trashScopeText,
  trashedAtText,
} from './trash'

function preview(over: Partial<TrashPreview> = {}): TrashPreview {
  return {
    workflow_id: 'wf-1',
    confirm_name: '我的会话',
    rounds: 3,
    queued: 0,
    images: 0,
    bytes: 2048,
    blockers: [],
    retention_days: 30,
    ...over,
  }
}

describe('会话回收站的前端口径（#292）', () => {
  test('确认名：去掉首尾空白后逐字相等，大小写与中间空白都要一致，要求的名字为空永不通过', () => {
    assert.equal(confirmNameMatches('我的会话', '我的会话'), true)
    assert.equal(confirmNameMatches('  我的会话 \n', '我的会话'), true)
    assert.equal(confirmNameMatches('我的会话', '  我的会话  '), true)
    assert.equal(confirmNameMatches('我的 会话', '我的会话'), false)
    assert.equal(confirmNameMatches('我的会话X', '我的会话'), false)
    assert.equal(confirmNameMatches('Wf-1', 'wf-1'), false)
    assert.equal(confirmNameMatches('', ''), false)
    assert.equal(confirmNameMatches('   ', '   '), false)
  })

  test('能不能提交：要有预览、没有拦截、名字输对、没在提交中', () => {
    assert.equal(canSubmitTrash(null, '我的会话', false), false)
    assert.equal(canSubmitTrash(preview(), '', false), false)
    assert.equal(canSubmitTrash(preview(), '我的会话', false), true)
    assert.equal(canSubmitTrash(preview(), '我的会话', true), false)
    assert.equal(canSubmitTrash(preview({ blockers: ['还有一轮没有归档'] }), '我的会话', false), false)
  })

  test('范围文字：没有截图 / 待投递消息的项不写；预览与回收站条目口径一致', () => {
    assert.equal(trashScopeText({ rounds: 3, images: 0, queued: 0, bytes: 2048 }), '共 3 轮对话 · 约 2.00 KB')
    assert.equal(
      trashScopeText({ rounds: 12, images: 4, queued: 2, bytes: 5 * 1024 * 1024 }),
      '共 12 轮对话 · 4 张截图 · 2 条待投递消息 · 约 5.00 MB',
    )
    assert.equal(
      trashItemScopeText({ rounds: 12, images: 4, queued: 2, size_bytes: 5 * 1024 * 1024 }),
      trashScopeText({ rounds: 12, images: 4, queued: 2, bytes: 5 * 1024 * 1024 }),
    )
    assert.equal(trashScopeText({ rounds: 1, images: 0, queued: 0, bytes: 0 }), '共 1 轮对话 · 约 0 B')
  })

  test('确认按钮把保留天数写在按钮上', () => {
    assert.equal(trashConfirmLabel(30), '移入回收站（保留 30 天，可恢复）')
    assert.equal(trashConfirmLabel(7), '移入回收站（保留 7 天，可恢复）')
  })

  test('剩余天数：0 天写今天到期；负数与小数按 0 / 向下取整；醒目程度 1 天内红、一周内黄', () => {
    assert.equal(daysLeftText(30), '还剩 30 天')
    assert.equal(daysLeftText(1), '还剩 1 天')
    assert.equal(daysLeftText(0), '今天到期')
    assert.equal(daysLeftText(-3), '今天到期')
    assert.equal(daysLeftText(2.9), '还剩 2 天')
    assert.equal(daysLeftTone(0), 'danger')
    assert.equal(daysLeftTone(1), 'danger')
    assert.equal(daysLeftTone(2), 'warn')
    assert.equal(daysLeftTone(7), 'warn')
    assert.equal(daysLeftTone(8), 'muted')
    assert.equal(daysLeftTone(30), 'muted')
  })

  test('删除时间：今天 / 昨天 / 本年 / 跨年；不合法的时间给空串', () => {
    const now = new Date(2026, 9, 29, 15, 0, 0)
    assert.equal(trashedAtText(new Date(2026, 9, 29, 9, 5, 0).toISOString(), now), '今天 09:05')
    assert.equal(trashedAtText(new Date(2026, 9, 28, 23, 59, 0).toISOString(), now), '昨天 23:59')
    assert.equal(trashedAtText(new Date(2026, 9, 16, 8, 0, 0).toISOString(), now), '10月16日 08:00')
    assert.equal(trashedAtText(new Date(2025, 11, 31, 8, 0, 0).toISOString(), now), '2025年12月31日 08:00')
    assert.equal(trashedAtText('不是时间', now), '')
    assert.equal(trashedAtText('', now), '')
  })

  test('显示名与恢复提示：标题优先，没有标题用工作流编号；编号被占用并回去时单独说明', () => {
    assert.equal(trashItemName({ title: ' 方案评审 ', workflow_id: 'wf-9' }), '方案评审')
    assert.equal(trashItemName({ title: '  ', workflow_id: 'wf-9' }), 'wf-9')
    assert.equal(
      restoreToastText({ workflow_id: 'wf-9', title: '方案评审', rounds: 4, queued: 0, merged: false }),
      '已恢复「方案评审」（共 4 轮），回到了归档库',
    )
    assert.equal(restoreToastText({ workflow_id: 'wf-9', title: '', rounds: 1, queued: 0, merged: false }), '已恢复「wf-9」（共 1 轮），回到了归档库')
    const merged = restoreToastText({ workflow_id: 'wf-9', title: '方案评审', rounds: 4, queued: 0, merged: true })
    assert.ok(merged.startsWith('已恢复「方案评审」（共 4 轮），回到了归档库。'), merged)
    assert.ok(merged.includes('并回去') && merged.includes('没有被改动'), merged)
  })
})

// ---------------------------------------------------------------------------
// 群聊回收站（#321）
// ---------------------------------------------------------------------------

function grant(over: Partial<GroupTrashGrant> = {}): GroupTrashGrant {
  return { id: 7, project_id: 3, project_name: '发布项目', scope_kind: 'project', scope_ref: '', role: 'read', ...over }
}

function groupPreview(over: Partial<GroupTrashPreview> = {}): GroupTrashPreview {
  return {
    group_id: 'grp:abcd1234',
    confirm_name: '联调群',
    archived: true,
    project_id: '3',
    project_name: '发布项目',
    messages: 42,
    members: 4,
    active_members: 2,
    bytes: 4096,
    grants: [],
    unread_mentions: 0,
    blockers: [],
    retention_days: 30,
    ...over,
  }
}

function groupItem(over: Partial<GroupTrashItem> = {}): GroupTrashItem {
  return {
    id: 1,
    group_id: 'grp:abcd1234',
    title: '联调群',
    members: 4,
    active_members: 2,
    messages: 42,
    revoked_grants: 0,
    size_bytes: 4096,
    trashed_at: '2026-11-04T10:00:00Z',
    expires_at: '2026-12-04T10:00:00Z',
    days_left: 30,
    ...over,
  }
}

function wfItem(over: Partial<TrashItem> = {}): TrashItem {
  return {
    id: 1,
    workflow_id: 'wf-1',
    title: '一个会话',
    rounds: 2,
    queued: 0,
    images: 0,
    size_bytes: 100,
    trashed_at: '2026-11-04T10:00:00Z',
    expires_at: '2026-12-04T10:00:00Z',
    days_left: 30,
    ...over,
  }
}

describe('群聊回收站的前端口径（#321）', () => {
  test('能不能提交：要有预览、没有拦截（例如还没归档）、群名输对、没在提交中', () => {
    assert.equal(canSubmitGroupTrash(null, '联调群', false), false)
    assert.equal(canSubmitGroupTrash(groupPreview(), '', false), false)
    assert.equal(canSubmitGroupTrash(groupPreview(), '联调群', false), true)
    assert.equal(canSubmitGroupTrash(groupPreview(), '  联调群 ', false), true, '首尾空白不算')
    assert.equal(canSubmitGroupTrash(groupPreview(), '联调', false), false)
    assert.equal(canSubmitGroupTrash(groupPreview(), '联调群', true), false)
    assert.equal(canSubmitGroupTrash(groupPreview({ blockers: ['群聊还没有归档'] }), '联调群', false), false)
    assert.equal(canSubmitGroupTrash(groupPreview({ confirm_name: '  ' }), '  ', false), false, '要求的名字为空永不通过')
  })

  test('范围文字：写明消息数、成员数、仍在群里的会话数；没有会话还在群里时明说；预览写「正文约」、回收站条目写「占用约」（两种体积口径不混）', () => {
    assert.equal(
      groupTrashScopeText({ messages: 42, members: 4, active_members: 2, bytes: 4096 }),
      '共 42 条消息 · 4 个成员（2 个会话仍在群里） · 正文约 4.00 KB',
    )
    assert.equal(
      groupTrashScopeText({ messages: 3, members: 3, active_members: 0, bytes: 0 }),
      '共 3 条消息 · 3 个成员（没有会话还在群里） · 正文约 0 B',
    )
    assert.equal(
      groupTrashItemScopeText(groupItem()),
      '共 42 条消息 · 4 个成员（2 个会话仍在群里） · 占用约 4.00 KB',
    )
    assert.equal(
      groupTrashItemScopeText(groupItem()),
      groupTrashScopeText({ messages: 42, members: 4, active_members: 2, bytes: 4096 }, '占用约'),
    )
  })

  test('显示名与授权说明：群名优先，没有群名退到群编号；授权一行写清项目 / 角色 / 范围', () => {
    assert.equal(groupTrashItemName({ title: ' 联调群 ', group_id: 'grp:1' }), '联调群')
    assert.equal(groupTrashItemName({ title: '  ', group_id: 'grp:1' }), 'grp:1')
    assert.equal(groupGrantLine(grant()), '项目「发布项目」 · 只读 · 整个项目')
    assert.equal(groupGrantLine(grant({ role: 'edit', scope_kind: 'module', scope_ref: 'chat' })), '项目「发布项目」 · 可编辑 · 模块 chat')
    assert.equal(groupGrantLine(grant({ project_name: '  ', project_id: 9 })), '项目 #9 · 只读 · 整个项目')
    assert.equal(groupGrantLine(grant({ project_name: undefined, project_id: 9, role: 'manage', scope_kind: 'tasks' })), '项目 #9 · 可管理 · 任务管理（派任务、编辑所有任务）')
    assert.equal(groupTrashItemGrantNote({ revoked_grants: 0 }), '')
    assert.equal(groupTrashItemGrantNote({ revoked_grants: -2 }), '')
    assert.equal(groupTrashItemGrantNote({ revoked_grants: 2 }), '删除时撤销了 2 条群授权，恢复后不会自动还原')
  })

  test('「会发生什么」：先说随群移走的、保留多久能否恢复，再说项目与会话不动；授权与未读提醒只在有的时候写', () => {
    const base = groupTrashEffectLines(groupPreview())
    assert.equal(base.length, 3)
    assert.ok(base[0].includes('42 条消息') && base[0].includes('保留 30 天') && base[0].includes('最近删除') && base[0].includes('无法找回'), base[0])
    assert.ok(base[1].includes('项目「发布项目」') && base[1].includes('会话本身都不会被删除') && base[1].includes('绑定随群一起移走'), base[1])
    assert.ok(base[2].includes('2 个仍在群里的会话') && base[2].includes('不再收到'), base[2])
    assert.ok(!base.join('\n').includes('撤销') && !base.join('\n').includes('未读'), '没有授权与未读提醒时不提')

    const full = groupTrashEffectLines(groupPreview({ grants: [grant(), grant({ id: 8 })], unread_mentions: 3, retention_days: 7 }))
    assert.equal(full.length, 5)
    assert.ok(full[0].includes('保留 7 天'), full[0])
    assert.ok(full[3].includes('2 条项目授权会被撤销') && full[3].includes('不会自动还原'), full[3])
    assert.ok(full[4].includes('3 条还没读的群聊 @ 提醒'), full[4])

    const noProject = groupTrashEffectLines(groupPreview({ project_name: undefined, project_id: undefined, active_members: 0 }))
    assert.equal(noProject[1], '项目与成员的会话本身都不会被删除。')
    assert.equal(noProject[2], '没有会话还在群里，没有成员会受到影响。')
  })

  test('移进回收站与恢复后的提示：保留天数、授权被撤销与不还原、项目绑定清空、成员记为已离开', () => {
    assert.equal(groupTrashedToastText('联调群', 'grp:1', 30, 0), '已移进回收站：「联调群」保留 30 天，可在归档库的「最近删除」里恢复')
    assert.equal(groupTrashedToastText(' ', 'grp:1', 7, 2), '已移进回收站：「grp:1」保留 7 天，可在归档库的「最近删除」里恢复。随群撤销了 2 条群授权')

    const r = (over: Partial<GroupTrashRestoreResult> = {}): GroupTrashRestoreResult => ({
      group_id: 'grp:1',
      title: '联调群',
      messages: 42,
      members: 4,
      left_members: 0,
      project_cleared: false,
      revoked_grants: [],
      ...over,
    })
    assert.equal(groupRestoreToastText(r()), '已恢复群聊「联调群」（42 条消息），仍是已归档状态')
    const all = groupRestoreToastText(r({ title: '', project_cleared: true, left_members: 2, revoked_grants: [grant(), grant({ id: 8 })] }))
    assert.equal(
      all,
      '已恢复群聊「grp:1」（42 条消息），仍是已归档状态。它原来绑定的项目已经不存在，绑定已清空。2 个成员的会话已经不存在，已记为离开群聊。删除时撤销的 2 条群授权不会自动还原，需要的话请重新授权：项目「发布项目」 · 只读 · 整个项目；项目「发布项目」 · 只读 · 整个项目',
    )
    // 授权清单逐条写出，最多 5 条，再多只写总数
    const many = groupRestoreToastText(r({ revoked_grants: Array.from({ length: 7 }, (_, i) => grant({ id: i + 1, project_name: `项目${i + 1}` })) }))
    assert.ok(many.includes('删除时撤销的 7 条群授权不会自动还原'), many)
    assert.ok(many.includes('项目「项目1」 · 只读 · 整个项目；项目「项目2」') && many.includes('项目「项目5」 · 只读 · 整个项目；……共 7 条'), many)
    assert.ok(!many.includes('项目6'), '超过 5 条的不逐条写')
  })

  test('回收站统一列表：会话与群聊按删除时间从新到旧；同时刻按 key 稳定排序；两张表的相同编号不会撞；时间不合法排到最后', () => {
    const entries = mergeTrashEntries(
      [
        wfItem({ id: 1, trashed_at: '2026-11-01T08:00:00Z' }),
        wfItem({ id: 2, trashed_at: '2026-11-03T08:00:00Z' }),
        wfItem({ id: 3, trashed_at: '不是时间' }),
      ],
      [
        groupItem({ id: 1, trashed_at: '2026-11-02T08:00:00Z' }),
        groupItem({ id: 2, trashed_at: '2026-11-03T08:00:00Z' }),
      ],
    )
    assert.deepEqual(
      entries.map(e => e.key),
      ['group:2', 'workflow:2', 'group:1', 'workflow:1', 'workflow:3'],
    )
    assert.deepEqual(entries.map(e => e.kind), ['group', 'workflow', 'group', 'workflow', 'workflow'])
    assert.equal(new Set(entries.map(e => e.key)).size, entries.length, 'key 全局唯一（两边的编号 1 / 2 相同）')
    assert.deepEqual(mergeTrashEntries([], []), [])
    // 只有一边有数据
    assert.deepEqual(mergeTrashEntries([], [groupItem({ id: 5 })]).map(e => e.key), ['group:5'])
    assert.deepEqual(mergeTrashEntries([wfItem({ id: 6 })], []).map(e => e.key), ['workflow:6'])
  })
})
