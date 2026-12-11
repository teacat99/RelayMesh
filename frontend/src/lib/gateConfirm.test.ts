// 运行：pnpm --dir frontend run test:unit
// 收尾门动作的两步确认（#387）：状态机、有效性判定与提示文字。
import { describe, test } from 'node:test'
import assert from 'node:assert/strict'
import {
  GATE_CONFIRM_MIN_GAP_MS,
  GATE_CONFIRM_MS,
  gateConfirmAria,
  gateConfirmCancelsOnKey,
  gateConfirmHint,
  gateConfirmHintVariants,
  gateConfirmIgnoresKey,
  gateConfirmKey,
  gateConfirmLabel,
  gateConfirmStep,
  gateConfirmStillValid,
  type GateAction,
  type GateArmed,
} from './gateConfirm'

const SHELVE = { action: 'shelve', taskId: 1012, seq: 12, state: 'doing' } as const
const REVIEW = { action: 'review', taskId: 1012, seq: 12, state: 'doing' } as const
const RELEASE = { action: 'release' } as const

/** 先按一下，拿到上膛的结果。 */
function armedBy(target: Parameters<typeof gateConfirmStep>[1], at = 1000): GateArmed {
  const r = gateConfirmStep(null, target, at)
  assert.equal(r.kind, 'arm')
  return (r as Extract<typeof r, { kind: 'arm' }>).armed
}

describe('gateConfirm 常量', () => {
  test('5 秒超时、350 毫秒最小间隔（用户要求的两个数）', () => {
    assert.equal(GATE_CONFIRM_MS, 5000)
    assert.equal(GATE_CONFIRM_MIN_GAP_MS, 350)
  })
})

describe('gateConfirmKey', () => {
  test('放行只有一个键，行上的动作带任务编号并区分动作', () => {
    assert.equal(gateConfirmKey('release'), 'release')
    assert.equal(gateConfirmKey('release', 7), 'release')
    assert.equal(gateConfirmKey('shelve', 1012), 'shelve:1012')
    assert.equal(gateConfirmKey('review', 1012), 'review:1012')
    assert.notEqual(gateConfirmKey('shelve', 1012), gateConfirmKey('review', 1012))
    assert.notEqual(gateConfirmKey('shelve', 1012), gateConfirmKey('shelve', 1013))
  })
})

describe('gateConfirmStep：第一次点只上膛，再点一次才确认', () => {
  test('没有上膛的按钮时，点任何一个都只是上膛，不会确认', () => {
    for (const target of [SHELVE, REVIEW, RELEASE]) {
      const r = gateConfirmStep(null, target, 5000)
      assert.equal(r.kind, 'arm', `${target.action} 第一次点不能直接生效`)
    }
  })

  test('上膛记下动作、任务编号、#N、当时的状态与时刻；放行不带任务信息', () => {
    const a = armedBy(SHELVE, 4242)
    assert.deepEqual(a, { key: 'shelve:1012', action: 'shelve', taskId: 1012, seq: 12, state: 'doing', at: 4242 })
    const r = armedBy({ action: 'release', taskId: 9, seq: 9, state: 'todo' }, 1)
    assert.deepEqual(r, { key: 'release', action: 'release', taskId: 0, seq: 0, state: '', at: 1 })
  })

  test('间隔不足 350 毫秒的第二次激活（手滑连点、双击）被忽略，仍然上膛', () => {
    const a = armedBy(SHELVE, 1000)
    for (const dt of [0, 1, 120, 349]) {
      assert.equal(gateConfirmStep(a, SHELVE, 1000 + dt).kind, 'ignore', `${dt} ms 不该确认`)
    }
  })

  test('恰好 350 毫秒起算有效，一直到 5 秒（含）都是确认', () => {
    const a = armedBy(SHELVE, 1000)
    for (const dt of [350, 351, 1200, 4999, 5000]) {
      assert.equal(gateConfirmStep(a, SHELVE, 1000 + dt).kind, 'confirm', `${dt} ms 应确认`)
    }
  })

  test('超过 5 秒（定时器被节流没来得及取消）：不算确认，按重新上膛处理并重新计时', () => {
    const a = armedBy(SHELVE, 1000)
    const r = gateConfirmStep(a, SHELVE, 1000 + GATE_CONFIRM_MS + 1)
    assert.equal(r.kind, 'arm')
    assert.equal((r as Extract<typeof r, { kind: 'arm' }>).armed.at, 1000 + GATE_CONFIRM_MS + 1)
  })

  test('浏览器标明是双击 / 三击里的第 2、3 下（detail ≥ 2）：即使隔得够久也不确认；detail 为 0（键盘）或 1 才确认', () => {
    const a = armedBy(REVIEW, 1000)
    assert.equal(gateConfirmStep(a, REVIEW, 1600, 2).kind, 'ignore')
    assert.equal(gateConfirmStep(a, REVIEW, 1600, 3).kind, 'ignore')
    assert.equal(gateConfirmStep(a, REVIEW, 1600, 1).kind, 'confirm')
    assert.equal(gateConfirmStep(a, REVIEW, 1600, 0).kind, 'confirm')
  })

  test('时钟倒退（间隔为负）：按忽略处理，不会误确认', () => {
    const a = armedBy(SHELVE, 1000)
    assert.equal(gateConfirmStep(a, SHELVE, 900).kind, 'ignore')
  })

  test('同一时刻只有一个上膛：点另一个按钮换成它上膛（不论间隔多久），原来的取消', () => {
    const a = armedBy(SHELVE, 1000)
    for (const other of [REVIEW, RELEASE, { ...SHELVE, taskId: 1013, seq: 13 }]) {
      const r = gateConfirmStep(a, other, 1000 + 2000)
      assert.equal(r.kind, 'arm', `${other.action}/${(other as { taskId?: number }).taskId ?? 0} 应换成它上膛`)
      assert.equal((r as Extract<typeof r, { kind: 'arm' }>).armed.at, 3000)
    }
  })

  test('换了按钮之后立刻点回原来的那个：重新上膛，不会把「旧的上膛」当成确认', () => {
    const a = armedBy(SHELVE, 1000)
    const b = gateConfirmStep(a, REVIEW, 1500)
    assert.equal(b.kind, 'arm')
    const armedB = (b as Extract<typeof b, { kind: 'arm' }>).armed
    assert.equal(gateConfirmStep(armedB, SHELVE, 2500).kind, 'arm')
  })

  test('确认之后（调用方清掉上膛）再点是新的一轮：只上膛', () => {
    assert.equal(gateConfirmStep(null, SHELVE, 9000).kind, 'arm')
  })
})

describe('gateConfirmStillValid：上膛的按钮还有没有意义', () => {
  const ctx = (over: Partial<Parameters<typeof gateConfirmStillValid>[1]> = {}) => ({
    on: true,
    releaseCan: true,
    tasks: [{ id: 1012, state: 'doing' }, { id: 1013, state: 'todo' }],
    ...over,
  })

  test('没有上膛的按钮：无所谓有效', () => {
    assert.equal(gateConfirmStillValid(null, ctx()), false)
  })

  test('行上的动作：那一行还在且状态没变才有效', () => {
    const a = armedBy(SHELVE)
    assert.equal(gateConfirmStillValid(a, ctx()), true)
    assert.equal(gateConfirmStillValid(a, ctx({ tasks: [{ id: 1013, state: 'todo' }] })), false, '那一行没了')
    assert.equal(gateConfirmStillValid(a, ctx({ tasks: [{ id: 1012, state: 'review' }, { id: 1013, state: 'todo' }] })), false, '被别人改了状态')
  })

  test('放行：门开着且放行此刻可用才有效', () => {
    const a = armedBy(RELEASE)
    assert.equal(gateConfirmStillValid(a, ctx()), true)
    assert.equal(gateConfirmStillValid(a, ctx({ releaseCan: false })), false, '已经放行 / 没有挡着的项了')
    assert.equal(gateConfirmStillValid(a, ctx({ on: false })), false, '门被关了')
  })

  test('门被关了：行上的动作也作废', () => {
    assert.equal(gateConfirmStillValid(armedBy(REVIEW), ctx({ on: false })), false)
  })
})

describe('按钮文字与提示', () => {
  const ACTIONS: GateAction[] = ['review', 'shelve', 'release']

  test('平时是原来的名字，上膛后都换成「确认…」', () => {
    assert.deepEqual(ACTIONS.map(a => gateConfirmLabel(a, false)), ['评审', '暂缓', '本次放行'])
    assert.deepEqual(ACTIONS.map(a => gateConfirmLabel(a, true)), ['确认评审', '确认暂缓', '确认放行'])
  })

  test('上膛的提示写明动作、任务编号与后果；三种后果各不相同（用户要求写清）', () => {
    const shelve = gateConfirmHint(armedBy(SHELVE))
    assert.ok(shelve.includes('#12') && shelve.includes('暂缓') && shelve.includes('决定先不做') && shelve.includes('覆盖'), shelve)
    const review = gateConfirmHint(armedBy(REVIEW))
    assert.ok(review.includes('#12') && review.includes('评审') && review.includes('球在你手里') && review.includes('覆盖'), review)
    const release = gateConfirmHint(armedBy(RELEASE))
    assert.ok(release.includes('本次放行') && release.includes('只放行这一轮') && release.includes('任务一个都不动') && release.includes('下次回复后自动复位'), release)
    assert.equal(new Set([shelve, review, release]).size, 3)
  })

  test('每条提示都写明有效时间，且不出现 undefined / NaN', () => {
    const all = [gateConfirmHint(null), gateConfirmHint(armedBy(SHELVE)), gateConfirmHint(armedBy(REVIEW)), gateConfirmHint(armedBy(RELEASE))]
    for (const h of all) {
      assert.ok(h.includes('5 秒'), h)
      assert.ok(!/undefined|NaN|\[object/.test(h), h)
    }
  })

  test('提示不写成长文（手机上字号被放到 12 px，弹层只有 288 px 宽）：每条不超过 60 个字', () => {
    for (const h of gateConfirmHintVariants()) {
      assert.ok([...h].length <= 60, `${[...h].length} 个字：${h}`)
    }
  })

  test('量尺文字：平时一句 + 三种上膛，编号取最宽；任何真实编号的提示都不比同动作的量尺长（格子够高，上膛前后说明行一样高）', () => {
    const v = gateConfirmHintVariants()
    assert.equal(v.length, 4)
    assert.equal(v[0], gateConfirmHint(null))
    assert.ok(v[1].includes('#9999') && v[1].includes('暂缓'), v[1])
    assert.ok(v[2].includes('#9999') && v[2].includes('评审'), v[2])
    assert.ok(!v[3].includes('#') && v[3].includes('本次放行'), v[3])
    for (const seq of [1, 12, 123, 1234, 9999]) {
      assert.ok([...gateConfirmHint(armedBy({ ...SHELVE, seq }))].length <= [...v[1]].length, `shelve #${seq}`)
      assert.ok([...gateConfirmHint(armedBy({ ...REVIEW, seq }))].length <= [...v[2]].length, `review #${seq}`)
    }
    assert.ok([...gateConfirmHint(armedBy(RELEASE))].length <= [...v[3]].length)
    assert.deepEqual(gateConfirmHintVariants(12)[1], gateConfirmHint(armedBy(SHELVE)), '自定义最宽编号时，量尺就是该编号的提示')
  })

  test('平时的提示讲清规则，没有任务编号', () => {
    const idle = gateConfirmHint(null)
    assert.ok(idle.includes('评审') && idle.includes('暂缓') && idle.includes('本次放行') && idle.includes('两次'), idle)
    assert.ok(!idle.includes('#'), idle)
  })

  test('无障碍名称读出具体任务与动作', () => {
    assert.equal(gateConfirmAria('shelve', 12), '再点一次确认：把 #12 置暂缓')
    assert.equal(gateConfirmAria('review', 12), '再点一次确认：把 #12 置评审')
    assert.equal(gateConfirmAria('release', 0), '再点一次确认：本次放行')
  })
})

describe('键盘', () => {
  test('方向键、Home / End、翻页、Tab 会把焦点移走：等于取消；回车 / 空格 / 字母不算', () => {
    for (const k of ['ArrowUp', 'ArrowDown', 'ArrowLeft', 'ArrowRight', 'Home', 'End', 'PageUp', 'PageDown', 'Tab']) {
      assert.equal(gateConfirmCancelsOnKey(k), true, k)
    }
    for (const k of ['Enter', ' ', 'a', 'Escape', 'Shift']) assert.equal(gateConfirmCancelsOnKey(k), false, k)
  })

  test('长按连发的 Enter / 空格被丢掉，第一下（repeat 为假）照常处理；别的键连发无所谓', () => {
    assert.equal(gateConfirmIgnoresKey('Enter', true), true)
    assert.equal(gateConfirmIgnoresKey(' ', true), true)
    assert.equal(gateConfirmIgnoresKey('Enter', false), false)
    assert.equal(gateConfirmIgnoresKey(' ', false), false)
    assert.equal(gateConfirmIgnoresKey('ArrowDown', true), false)
  })
})
