import { test, describe } from 'node:test'
import assert from 'node:assert/strict'
import type { FeedbackSession } from '../api/types'
import {
  boardCountText,
  boardLabel,
  boardWhyText,
  buildProjectSessionRows,
  groupMembersText,
  groupsSummaryText,
  pickBoardKey,
  roundsText,
  sessionsSummaryText,
} from './projectOverview'

function sess(over: Partial<FeedbackSession> & { session_id: string; created_at: string }): FeedbackSession {
  return { summary: '', status: 'completed', ...over } as FeedbackSession
}

describe('buildProjectSessionRows（项目成员工作流 → 会话页签的行）', () => {
  const sessions = [
    sess({ session_id: 's1', workflow_id: 'wf-a', title: '甲', created_at: '2026-10-29T01:00:00Z', updated_at: '2026-10-29T01:05:00Z', status: 'completed', project_directory: '/p/a', host_name: 'h1' }),
    sess({ session_id: 's2', workflow_id: 'wf-a', title: '甲（新）', created_at: '2026-10-29T02:00:00Z', updated_at: '2026-10-29T02:10:00Z', status: 'completed', summary: '最新汇报' }),
    sess({ session_id: 's3', workflow_id: 'wf-b', title: '乙', created_at: '2026-10-29T03:00:00Z', updated_at: '2026-10-29T03:00:00Z', status: 'pending' }),
    sess({ session_id: 's4', workflow_id: 'wf-other', title: '别的项目', created_at: '2026-10-29T04:00:00Z', status: 'completed' }),
  ]

  test('只取项目成员；标题与摘要取最新一行，轮次状态同侧栏（有待答复取 pending）', () => {
    const rows = buildProjectSessionRows(['wf-a', 'wf-b', 'wf-gone'], sessions)
    assert.deepEqual(rows.map(r => r.workflowId), ['wf-b', 'wf-a', 'wf-gone'])
    const a = rows.find(r => r.workflowId === 'wf-a')!
    assert.equal(a.title, '甲（新）')
    assert.equal(a.summary, '最新汇报')
    assert.equal(a.roundStatus, 'completed')
    assert.equal(a.raw?.session_id, 's2')
    assert.equal(a.rounds, 2)
    assert.equal(rows.find(r => r.workflowId === 'wf-b')!.roundStatus, 'pending')
  })

  test('较早的一行还在等答复时，轮次状态是 pending、代表会话取那一行', () => {
    const list = [
      sess({ session_id: 'old', workflow_id: 'wf-x', created_at: '2026-10-29T01:00:00Z', status: 'pending' }),
      sess({ session_id: 'new', workflow_id: 'wf-x', created_at: '2026-10-29T02:00:00Z', status: 'completed' }),
    ]
    const [row] = buildProjectSessionRows(['wf-x'], list)
    assert.equal(row.roundStatus, 'pending')
    assert.equal(row.raw?.session_id, 'old')
  })

  test('不在会话列表里的成员排最后，标题回退为工作流编号、inList=false', () => {
    const rows = buildProjectSessionRows(['wf-gone', 'wf-a'], sessions)
    assert.equal(rows[rows.length - 1].workflowId, 'wf-gone')
    const gone = rows[rows.length - 1]
    assert.equal(gone.inList, false)
    assert.equal(gone.title, 'wf-gone')
    assert.equal(gone.raw, null)
    assert.equal(gone.lastAt, '')
  })

  test('在列表里的按最近动静从新到旧；动静相同按工作流编号', () => {
    const list = [
      sess({ session_id: 'a', workflow_id: 'wf-2', created_at: '2026-10-29T01:00:00Z', updated_at: '2026-10-29T05:00:00Z' }),
      sess({ session_id: 'b', workflow_id: 'wf-1', created_at: '2026-10-29T01:00:00Z', updated_at: '2026-10-29T05:00:00Z' }),
      sess({ session_id: 'c', workflow_id: 'wf-3', created_at: '2026-10-29T01:00:00Z', updated_at: '2026-10-29T06:00:00Z' }),
    ]
    assert.deepEqual(buildProjectSessionRows(['wf-1', 'wf-2', 'wf-3'], list).map(r => r.workflowId), ['wf-3', 'wf-1', 'wf-2'])
  })

  test('智能体最近一次交互比会话行更新时，最近动静取它', () => {
    const list = [sess({ session_id: 'a', workflow_id: 'wf-1', created_at: '2026-10-29T01:00:00Z', updated_at: '2026-10-29T01:00:00Z', agent_last_activity_at: '2026-10-29T09:00:00Z' })]
    assert.equal(buildProjectSessionRows(['wf-1'], list)[0].lastAt, '2026-10-29T09:00:00Z')
  })

  test('轮数取服务端总数与列表行数较大者', () => {
    assert.equal(buildProjectSessionRows(['wf-a'], sessions, { 'wf-a': 7 })[0].rounds, 7)
    assert.equal(buildProjectSessionRows(['wf-a'], sessions, { 'wf-a': 1 })[0].rounds, 2)
    assert.equal(buildProjectSessionRows(['wf-gone'], sessions, { 'wf-gone': 3 })[0].rounds, 3)
  })

  test('工作流编号去重、空编号忽略；成员为空 → 空列表', () => {
    assert.equal(buildProjectSessionRows(['wf-a', 'wf-a', ''], sessions).length, 1)
    assert.deepEqual(buildProjectSessionRows([], sessions), [])
  })

  test('没有标题时写「工作流: 编号」；目录与主机取最新一行', () => {
    const list = [sess({ session_id: 'a', workflow_id: 'wf-1', created_at: '2026-10-29T01:00:00Z', project_directory: '/p/x', host_name: 'h' })]
    const [row] = buildProjectSessionRows(['wf-1'], list)
    assert.equal(row.title, '工作流: wf-1')
    assert.equal(row.directory, '/p/x')
    assert.equal(row.host, 'h')
  })

  test('不改传入的数组', () => {
    const copy = JSON.stringify(sessions)
    buildProjectSessionRows(['wf-a', 'wf-b'], sessions)
    assert.equal(JSON.stringify(sessions), copy)
  })
})

describe('会话页签的文案', () => {
  test('sessionsSummaryText', () => {
    assert.equal(sessionsSummaryText([]), '')
    const rows = buildProjectSessionRows(['wf-a', 'wf-gone'], [sess({ session_id: 'a', workflow_id: 'wf-a', created_at: '2026-10-29T01:00:00Z' })])
    assert.equal(sessionsSummaryText(rows), '共 2 个会话，其中 1 个会话还没载入')
    assert.equal(sessionsSummaryText(rows.filter(r => r.inList)), '共 1 个会话')
  })

  test('roundsText：1 轮不写', () => {
    assert.equal(roundsText(0), '')
    assert.equal(roundsText(1), '')
    assert.equal(roundsText(12), '12 轮')
  })
})

describe('群聊页签的文案', () => {
  test('groupMembersText：有本项目成员数就写「本项目 N 位」，别处来的另写；没有（全局列表）退回总人数', () => {
    assert.equal(groupMembersText({ member_count: 6 }), '6 位成员')
    assert.equal(groupMembersText({ member_count: 3, project_members: 0 }), '3 位成员')
    // member_count 含「你」：全是本项目的智能体 + 你 = 3 人，也只写本项目的 2 位，不写成「3 位成员 · 本项目 2 位」
    assert.equal(groupMembersText({ member_count: 3, project_members: 2 }), '本项目 2 位成员')
    assert.equal(groupMembersText({ member_count: 3, project_members: 2, other_members: 0 }), '本项目 2 位成员')
    assert.equal(groupMembersText({ member_count: 6, project_members: 2, other_members: 3 }), '本项目 2 位 · 另有 3 位来自别处')
  })

  test('groupsSummaryText：点名优先于未读', () => {
    assert.equal(groupsSummaryText([]), '')
    assert.equal(groupsSummaryText([{ unread: 0, mentioned: 0 }]), '共 1 个群聊')
    assert.equal(groupsSummaryText([{ unread: 3, mentioned: 0 }, { unread: 2, mentioned: 0 }]), '共 2 个群聊，5 条未读')
    assert.equal(groupsSummaryText([{ unread: 3, mentioned: 1 }, { unread: 2, mentioned: 0 }]), '共 2 个群聊，1 条点名了你')
  })
})

describe('任务页签的板', () => {
  const own = { own: true, kind: 'project' as const, workflow_id: 'wf-a' }

  test('boardLabel：项目板 / 别的项目的板 / 独立板', () => {
    assert.equal(boardLabel(own), '项目任务板')
    assert.equal(boardLabel({ own: false, kind: 'project', project_name: '暗室', workflow_id: 'wf-z' }), '暗室的任务板')
    assert.equal(boardLabel({ own: false, kind: 'project', workflow_id: 'wf-z' }), '另一个项目的任务板')
    assert.equal(boardLabel({ own: false, kind: 'standalone', workflow_id: 'wf-s' }, [{ workflow_id: 'wf-s', title: '终端会话' }]), '终端会话 的独立板')
    assert.equal(boardLabel({ own: false, kind: 'standalone', workflow_id: 'wf-s' }), 'wf-s 的独立板')
  })

  test('boardCountText', () => {
    assert.equal(boardCountText({ total: 0, active: 0, doing: 0, review: 0 }), '还没有任务')
    assert.equal(boardCountText({ total: 15, active: 4, doing: 2, review: 1 }), '未完成 4 · 进行中 2 · 验证中 1 · 共 15')
    assert.equal(boardCountText({ total: 5, active: 0, doing: 0, review: 0 }), '未完成 0 · 共 5')
  })

  test('boardWhyText：自己的板不解释，别的板说明为什么在这里', () => {
    assert.equal(boardWhyText({ own: true, kind: 'project' }), '')
    assert.match(boardWhyText({ own: false, kind: 'standalone' }), /独立板/)
    assert.match(boardWhyText({ own: false, kind: 'project' }), /另一个项目/)
  })

  test('pickBoardKey：想要的 → 服务端默认 → 第一张 → 空', () => {
    const boards = [{ board_key: 'p1' }, { board_key: 'w:x' }]
    assert.equal(pickBoardKey(boards, 'w:x', 'p1'), 'w:x')
    assert.equal(pickBoardKey(boards, 'gone', 'w:x'), 'w:x')
    assert.equal(pickBoardKey(boards, '', 'gone'), 'p1')
    assert.equal(pickBoardKey([], 'a', 'b'), '')
  })
})
