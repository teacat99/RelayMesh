// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import {
  UPGRADE_HOLD_DEFAULT_SECONDS,
  UPGRADE_HOLD_MAX_SECONDS,
  UPGRADE_HOLD_OPTIONS,
  effectiveUpgradeHold,
  formatUpgradeHold,
  parseUpgradeHoldInput,
  upgradeFrontStatus,
  upgradeHoldExplain,
  upgradeHoldMismatch,
} from './upgradeHold'
import type { UpgradeFrontInfo } from '../api/types'

const info = (over: Partial<UpgradeFrontInfo> = {}): UpgradeFrontInfo => ({
  enabled: true,
  hold_seconds: 30,
  configured_hold_seconds: -1,
  default_hold_seconds: 30,
  max_hold_seconds: 120,
  synced: true,
  ...over,
})

describe('常量与选项', () => {
  it('默认 30 秒、上限 120 秒（与 Go 端 internal/front 一致）', () => {
    assert.equal(UPGRADE_HOLD_DEFAULT_SECONDS, 30)
    assert.equal(UPGRADE_HOLD_MAX_SECONDS, 120)
  })
  it('预设选项都在合法范围内、互不重复、含默认值与「不等待」', () => {
    const values = UPGRADE_HOLD_OPTIONS.map(o => o.value)
    assert.equal(new Set(values).size, values.length)
    for (const v of values) assert.ok(v >= 0 && v <= UPGRADE_HOLD_MAX_SECONDS, `选项 ${v} 越界`)
    assert.ok(values.includes(0))
    assert.ok(values.includes(UPGRADE_HOLD_DEFAULT_SECONDS))
  })
})

describe('effectiveUpgradeHold：设置里的值 → 生效秒数', () => {
  it('没设过（缺失 / null / 负数 / 非数字）用默认值', () => {
    for (const v of [undefined, null, -1, -30, 'abc', '30', NaN, Infinity, {}, []]) {
      assert.equal(effectiveUpgradeHold(v), UPGRADE_HOLD_DEFAULT_SECONDS, `输入 ${String(v)}`)
    }
  })
  it('0 是有效值（不等待），不能被当成缺失', () => {
    assert.equal(effectiveUpgradeHold(0), 0)
  })
  it('合法值原样返回；超上限取上限；小数向下取整', () => {
    assert.equal(effectiveUpgradeHold(15), 15)
    assert.equal(effectiveUpgradeHold(120), 120)
    assert.equal(effectiveUpgradeHold(121), 120)
    assert.equal(effectiveUpgradeHold(100000), 120)
    assert.equal(effectiveUpgradeHold(44.9), 44)
  })
})

describe('parseUpgradeHoldInput：输入框内容 → 合法秒数或 null', () => {
  it('合法的整数（含首尾空白）', () => {
    assert.equal(parseUpgradeHoldInput('0'), 0)
    assert.equal(parseUpgradeHoldInput(' 45 '), 45)
    assert.equal(parseUpgradeHoldInput('120'), 120)
    assert.equal(parseUpgradeHoldInput(7), 7)
  })
  it('空串、小数、负数、超上限、带单位 / 文字、科学计数法一律不合法', () => {
    for (const v of ['', '   ', '30.5', '-1', '121', '9999', '30秒', 'abc', '1e2', '+5', '0x10', '００']) {
      assert.equal(parseUpgradeHoldInput(v), null, `输入 ${JSON.stringify(v)}`)
    }
    for (const v of [30.5, -1, 121, NaN, Infinity, null, undefined, true, {}]) {
      assert.equal(parseUpgradeHoldInput(v), null, `输入 ${String(v)}`)
    }
  })
  it('过长的数字串不会因溢出而误判为合法', () => {
    assert.equal(parseUpgradeHoldInput('00000000000000000000030'), null)
    assert.equal(parseUpgradeHoldInput('99999999999999999999'), null)
  })
})

describe('formatUpgradeHold：人话写法', () => {
  it('0 与非法值是「不等待」', () => {
    assert.equal(formatUpgradeHold(0), '不等待')
    assert.equal(formatUpgradeHold(-5), '不等待')
    assert.equal(formatUpgradeHold(NaN), '不等待')
  })
  it('不足一分钟用秒，整分钟用分钟，其余分 + 秒', () => {
    assert.equal(formatUpgradeHold(1), '1 秒')
    assert.equal(formatUpgradeHold(45), '45 秒')
    assert.equal(formatUpgradeHold(60), '1 分钟')
    assert.equal(formatUpgradeHold(90), '1 分 30 秒')
    assert.equal(formatUpgradeHold(120), '2 分钟')
  })
})

describe('upgradeHoldExplain：说明行', () => {
  it('0 与非 0 的说明不同，且都不会声称「已执行」', () => {
    const zero = upgradeHoldExplain(0)
    assert.match(zero, /不等待/)
    assert.match(zero, /未执行/)
    const some = upgradeHoldExplain(45)
    assert.match(some, /最多等 45 秒/)
    assert.match(some, /升级中/)
  })
  it('等得久了（≥ 45 秒）提醒外层反向代理的读超时要更大；默认的 30 秒和更短的不啰嗦', () => {
    for (const n of [45, 60, 120]) {
      assert.match(upgradeHoldExplain(n), /反向代理.*读超时.*大于这个值.*504/, `${n} 秒应带反代提醒`)
    }
    for (const n of [0, 15, 30, 44]) {
      assert.doesNotMatch(upgradeHoldExplain(n), /反向代理/, `${n} 秒不该带反代提醒`)
    }
  })
})

describe('upgradeFrontStatus：前置门状态', () => {
  it('还没取到', () => {
    assert.equal(upgradeFrontStatus(null).kind, 'unknown')
  })
  it('没部署前置门：说明设置会保存、部署后生效', () => {
    const s = upgradeFrontStatus(info({ enabled: false, synced: false }))
    assert.equal(s.kind, 'disabled')
    assert.match(s.text, /没有部署/)
    assert.match(s.text, /部署后自动生效/)
  })
  it('已部署但文件还没同步', () => {
    assert.equal(upgradeFrontStatus(info({ synced: false })).kind, 'pending')
  })
  it('已部署且已同步：带上当前生效的等待时长', () => {
    const s = upgradeFrontStatus(info({ hold_seconds: 90 }))
    assert.equal(s.kind, 'synced')
    assert.match(s.text, /1 分 30 秒/)
    assert.match(upgradeFrontStatus(info({ hold_seconds: 0 })).text, /不等待/)
  })
})

describe('upgradeHoldMismatch：本地选择与服务端生效值不一致', () => {
  it('一致不报；不一致报；没数据不报', () => {
    assert.equal(upgradeHoldMismatch(45, info({ hold_seconds: 45 })), false)
    assert.equal(upgradeHoldMismatch(45, info({ hold_seconds: 30 })), true)
    assert.equal(upgradeHoldMismatch(undefined, info({ hold_seconds: 30 })), false)
    assert.equal(upgradeHoldMismatch(0, info({ hold_seconds: 0 })), false)
    assert.equal(upgradeHoldMismatch(0, info({ hold_seconds: 30 })), true)
    assert.equal(upgradeHoldMismatch(45, null), false)
  })
})
