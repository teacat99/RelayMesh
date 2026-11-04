// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { costSuffix, costText, estimateCost, formatCost, formatMoney, formatUnitPrice, priceFromConfig, type PriceSetting } from './searchSemanticCost'

const cny: PriceSetting = { perMillion: 0.5, currency: '¥' }

describe('priceFromConfig', () => {
  it('单价大于 0 且有币种才算设置了；币种去首尾空白', () => {
    assert.deepEqual(priceFromConfig({ price_per_million: 0.5, price_currency: ' ¥ ' }), { perMillion: 0.5, currency: '¥' })
  })
  it('没设单价、没有币种、数值异常：都是 null（费用显示随之隐藏）', () => {
    assert.equal(priceFromConfig({ price_per_million: 0, price_currency: '¥' }), null)
    assert.equal(priceFromConfig({ price_per_million: 0.5, price_currency: '' }), null)
    assert.equal(priceFromConfig({ price_per_million: 0.5, price_currency: '   ' }), null)
    assert.equal(priceFromConfig({ price_per_million: -1, price_currency: '¥' }), null)
    assert.equal(priceFromConfig({ price_per_million: Number.NaN, price_currency: '¥' }), null)
    assert.equal(priceFromConfig({}), null)
    assert.equal(priceFromConfig(null), null)
    assert.equal(priceFromConfig(undefined), null)
  })
})

describe('estimateCost', () => {
  it('token 数 ÷ 一百万 × 单价', () => {
    assert.equal(estimateCost(1_000_000, cny), 0.5)
    assert.equal(estimateCost(3_231_781, cny)?.toFixed(4), '1.6159')
    assert.equal(estimateCost(0, cny), 0)
  })
  it('没有单价或 token 数异常：null', () => {
    assert.equal(estimateCost(1_000_000, null), null)
    assert.equal(estimateCost(-1, cny), null)
    assert.equal(estimateCost(Number.NaN, cny), null)
    assert.equal(estimateCost(Number.POSITIVE_INFINITY, cny), null)
  })
})

describe('formatMoney / formatCost / costText / costSuffix', () => {
  it('常见币种符号写在数字前面，其余写在后面', () => {
    assert.equal(formatMoney(1.5, '¥'), '¥1.50')
    assert.equal(formatMoney(1.5, '$'), '$1.50')
    assert.equal(formatMoney(1.5, '€'), '€1.50')
    assert.equal(formatMoney(1.5, '元'), '1.50 元')
    assert.equal(formatMoney(1.5, 'USD'), '1.50 USD')
    assert.equal(formatMoney(1.5, ' RMB '), '1.50 RMB')
  })
  it('千位分隔；一万以上不要小数', () => {
    assert.equal(formatMoney(1234.5, '¥'), '¥1,234.50')
    assert.equal(formatMoney(12345.67, '¥'), '¥12,346')
  })
  it('估算费用带「约」；不足一分写「不到」；零不带「约」', () => {
    assert.equal(formatCost(1.6159, cny), '约 ¥1.62')
    assert.equal(formatCost(0.004, cny), '不到 ¥0.01')
    assert.equal(formatCost(0.0000032, cny), '不到 ¥0.01')
    assert.equal(formatCost(0.005, cny), '约 ¥0.01')
    assert.equal(formatCost(0, cny), '¥0.00')
  })
  it('没有单价或算不出：空串', () => {
    assert.equal(formatCost(null, cny), '')
    assert.equal(formatCost(1, null), '')
    assert.equal(formatCost(Number.NaN, cny), '')
    assert.equal(costText(1_000_000, null), '')
    assert.equal(costSuffix(1_000_000, null), '')
  })
  it('formatUnitPrice 原样写出单价，不取整', () => {
    assert.equal(formatUnitPrice({ perMillion: 0.5, currency: '¥' }), '¥0.5 / 百万 token')
    assert.equal(formatUnitPrice({ perMillion: 0.000001, currency: '$' }), '$0.000001 / 百万 token')
    assert.equal(formatUnitPrice({ perMillion: 4, currency: '元' }), '4 元 / 百万 token')
  })
  it('costText 与 costSuffix', () => {
    assert.equal(costText(3_231_781, cny), '约 ¥1.62')
    assert.equal(costText(100_000, { perMillion: 4, currency: '元' }), '约 0.40 元')
    assert.equal(costSuffix(3_231_781, cny), '，按你设置的单价约 ¥1.62')
  })
})
