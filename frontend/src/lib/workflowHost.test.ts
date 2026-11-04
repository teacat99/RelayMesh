import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import type { WorkflowHostChange, WorkflowHostInfo } from '../api/workflowHost'
import {
  autoHostHint,
  describeHostChange,
  hostSource,
  hostSourceText,
  projectChangeLine,
  setBlockedReason,
} from './workflowHost'

function info(over: Partial<WorkflowHostInfo> = {}): WorkflowHostInfo {
  return { workflow_id: 'wf-a', host: 'tkydev', override: '', project: null, ...over }
}

function change(over: Partial<WorkflowHostChange> = {}): WorkflowHostChange {
  return {
    workflow_id: 'wf-a',
    op: 'set',
    from_host: 'relaymesh-prod',
    from_override: '',
    to_host: 'tkydev',
    sessions_to_move: 3,
    queued_to_move: 1,
    pending: 0,
    project_dir: '',
    project_before: null,
    project_after: null,
    project_after_known: true,
    noop: false,
    applied: false,
    ...over,
  }
}

describe('hostSource：现在的主机是怎么来的', () => {
  it('有固定值就是固定，优先于凭据与全局', () => {
    assert.equal(hostSource(info({ override: 'tkydev', credential_host: 'tkydev', global_host: 'tkydev' })), 'override')
  })

  it('没有固定时，主机与凭据绑定的主机一致（忽略大小写与首尾空白）= 凭据', () => {
    assert.equal(hostSource(info({ host: 'TkyDev', credential_host: ' tkydev ' })), 'credential')
  })

  it('凭据没绑主机或对不上，再看全局设置', () => {
    assert.equal(hostSource(info({ host: 'hub-a', credential_host: 'tkydev', global_host: 'hub-a' })), 'global')
  })

  it('都对不上 = 其他（环境变量 / 沿用 / 默认），空来源不会误判成一致', () => {
    assert.equal(hostSource(info({ host: '', credential_host: '', global_host: '' })), 'other')
    assert.equal(hostSource(info({ host: 'x', credential_host: 'y', global_host: 'z' })), 'other')
  })
})

describe('hostSourceText / autoHostHint：说明文字', () => {
  it('四种来源各有一句话，凭据名写进去', () => {
    assert.match(hostSourceText(info({ override: 'a' })), /固定了主机/)
    assert.match(hostSourceText(info({ credential_host: 'tkydev', credential_name: '开发机' })), /凭据「开发机」绑定/)
    assert.match(hostSourceText(info({ host: 'g', global_host: 'g' })), /全局主机名/)
    assert.match(hostSourceText(info({ host: 'q' })), /环境变量/)
  })

  it('清除之后的去向：凭据 > 全局 > 其他', () => {
    assert.match(autoHostHint(info({ credential_host: 'tkydev', credential_name: '开发机' })), /凭据「开发机」绑定的主机「tkydev」/)
    assert.match(autoHostHint(info({ global_host: 'hub-a' })), /全局主机名「hub-a」/)
    assert.match(autoHostHint(info()), /环境变量/)
  })
})

describe('projectChangeLine：项目归属前后对比', () => {
  it('没有目录就谈不上归属', () => {
    assert.equal(projectChangeLine(change({ project_dir: '' })), null)
    assert.equal(projectChangeLine(change({ project_dir: '   ' })), null)
  })

  it('归属不变：不告警', () => {
    const p = { id: 7, name: 'idcm' }
    const line = projectChangeLine(change({ project_dir: '/w', project_before: p, project_after: p }))
    assert.equal(line?.warn, false)
    assert.match(line?.text ?? '', /归属不变：项目「idcm」/)
    const none = projectChangeLine(change({ project_dir: '/w' }))
    assert.match(none?.text ?? '', /不属于任何项目/)
    assert.equal(none?.warn, false)
  })

  it('换项目 / 移出 / 加入都告警，并解释成员按（主机，目录）认', () => {
    const a = { id: 1, name: 'A' }
    const b = { id: 2, name: 'B' }
    const move = projectChangeLine(change({ project_dir: '/w', project_before: a, project_after: b }))
    assert.equal(move?.warn, true)
    assert.match(move?.text ?? '', /从项目「A」移到项目「B」/)
    assert.match(move?.text ?? '', /主机 \+ 目录/)

    const out = projectChangeLine(change({ project_dir: '/w', project_before: a, project_after: null }))
    assert.equal(out?.warn, true)
    assert.match(out?.text ?? '', /移出项目「A」/)

    const into = projectChangeLine(change({ project_dir: '/w', project_before: null, project_after: b }))
    assert.equal(into?.warn, true)
    assert.match(into?.text ?? '', /加入项目「B」/)
  })

  it('清除固定时改后归属未知：只说明取决于下一轮，不告警', () => {
    const line = projectChangeLine(change({ op: 'clear', project_dir: '/w', project_before: { id: 1, name: 'A' }, project_after_known: false }))
    assert.equal(line?.warn, false)
    assert.match(line?.text ?? '', /现在项目「A」；清除后取决于下一轮汇报算出的主机/)
  })
})

describe('describeHostChange：预览区块', () => {
  it('固定：写明改写的会话与排队追加条数', () => {
    const v = describeHostChange(change())
    assert.equal(v.headline, '把这个会话的主机固定为「tkydev」')
    assert.match(v.lines[0], /名下 3 条会话、1 条排队中的追加会一并改成「tkydev」/)
    assert.deepEqual(v.warnings, [])
    assert.equal(v.noop, false)
  })

  it('固定：没有排队追加就不提；记录本来就是这个主机时只说记下固定', () => {
    assert.match(describeHostChange(change({ queued_to_move: 0 })).lines[0], /名下 3 条会话会一并改成/)
    assert.doesNotMatch(describeHostChange(change({ queued_to_move: 0 })).lines[0], /排队/)
    const same = describeHostChange(change({ sessions_to_move: 0, queued_to_move: 0 }))
    assert.match(same.lines[0], /本来就是这个主机，不需要改写，只记下你的固定/)
  })

  it('改前已有固定值：提示之前固定的是谁', () => {
    const v = describeHostChange(change({ from_override: 'old-host' }))
    assert.ok(v.lines.some(l => l.includes('之前固定的是「old-host」')))
  })

  it('清除：已有记录保持现在的标签', () => {
    const v = describeHostChange(change({ op: 'clear', to_host: '', from_host: 'tkydev', sessions_to_move: 0, queued_to_move: 0 }))
    assert.equal(v.headline, '清除固定，主机回到自动计算')
    assert.match(v.lines[0], /保持现在的标签「tkydev」，不会被改写/)
  })

  it('项目归属会变放进 warnings；有等回复的轮次放进说明', () => {
    const v = describeHostChange(change({
      project_dir: '/w', project_before: { id: 1, name: 'A' }, project_after: null, pending: 2,
    }))
    assert.equal(v.warnings.length, 1)
    assert.match(v.warnings[0], /移出项目「A」/)
    assert.ok(v.lines.some(l => l.includes('2 轮仍在等你回复')))
  })

  it('空操作：只给一句话，保存要禁用', () => {
    const set = describeHostChange(change({ noop: true }))
    assert.equal(set.noop, true)
    assert.match(set.headline, /已经固定为「tkydev」/)
    assert.deepEqual([set.lines, set.warnings], [[], []])
    assert.match(describeHostChange(change({ op: 'clear', noop: true, to_host: '' })).headline, /没有固定过主机/)
  })
})

describe('setBlockedReason：保存并固定的拦截', () => {
  it('没填不能保存', () => {
    assert.match(setBlockedReason({ override: '' }, '  '), /输入要固定的主机名/)
  })

  it('和已固定的相同不能保存', () => {
    assert.match(setBlockedReason({ override: 'tkydev' }, 'tkydev'), /没有改动/)
  })

  it('不同的值可以保存（包括「固定成当前自动算出来的主机」）', () => {
    assert.equal(setBlockedReason({ override: '' }, 'tkydev'), '')
    assert.equal(setBlockedReason({ override: 'a' }, 'b'), '')
  })
})
