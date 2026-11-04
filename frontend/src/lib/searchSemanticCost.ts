// 语义检索的费用估算（#273）：用户自己填「每百万 token 的单价」和币种标记，界面据此把 token 数换算成估算费用。
//
// 只是展示：
//  - 不预置任何价格（价格由用户按所用服务的官方信息填写，Hub 不替人猜）；
//  - 不参与额度、外呼与任何限流判断（额度仍然只按 token 数算）；
//  - 估算 = token 数 ÷ 1,000,000 × 单价：不含税费、阶梯价、折扣或免费额度，与实际账单会有出入；
//  - 一律按「当前保存的单价」换算，包括历史各天——单价调整过的话，历史数字只是按新价格重算，不是当时的账单。

/** 已设置的单价。没设置（单价为 0 或没有币种）时用 null 表示，所有费用显示随之隐藏。 */
export interface PriceSetting {
  /** 每百万 token 的价格，大于 0。 */
  perMillion: number
  /** 币种标记：¥、$、元、USD……（已去首尾空白，非空）。 */
  currency: string
}

/** 从已保存的配置取出单价；没设置返回 null。 */
export function priceFromConfig(c: { price_per_million?: number; price_currency?: string } | null | undefined): PriceSetting | null {
  const per = Number(c?.price_per_million)
  const currency = (c?.price_currency ?? '').trim()
  if (!Number.isFinite(per) || per <= 0 || !currency) return null
  return { perMillion: per, currency }
}

/** token 数换算成估算费用；没有单价或 token 数不是有限的非负数时返回 null。 */
export function estimateCost(tokens: number, price: PriceSetting | null): number | null {
  if (!price || !Number.isFinite(tokens) || tokens < 0) return null
  return (tokens / 1_000_000) * price.perMillion
}

/** 这些币种标记习惯写在数字前面（¥1.62）；其余写在后面（1.62 元 / 1.62 USD）。 */
const PREFIX_SYMBOLS = new Set(['¥', '￥', '$', '€', '£', '₩', '₹', '₽', '฿', '₫', '₺', '₴'])

/** 金额（两位小数，万元以上取整）带上币种标记。 */
export function formatMoney(amount: number, currency: string): string {
  const cur = currency.trim()
  const big = amount >= 10_000
  const text = amount.toLocaleString('zh-CN', { minimumFractionDigits: big ? 0 : 2, maximumFractionDigits: big ? 0 : 2 })
  return PREFIX_SYMBOLS.has(cur) ? `${cur}${text}` : `${text} ${cur}`
}

/** 单价本身的写法（不取整，最多 6 位小数）：¥0.5 / 百万 token；0.4 元 / 百万 token。 */
export function formatUnitPrice(price: PriceSetting): string {
  const text = String(price.perMillion)
  return PREFIX_SYMBOLS.has(price.currency) ? `${price.currency}${text} / 百万 token` : `${text} ${price.currency} / 百万 token`
}

/** 估算费用的一句话写法：约 ¥1.62；不足一分的写「不到 ¥0.01」；没有单价（或算不出）返回空串。 */
export function formatCost(cost: number | null, price: PriceSetting | null): string {
  if (cost === null || !price || !Number.isFinite(cost)) return ''
  if (cost <= 0) return formatMoney(0, price.currency)
  if (cost < 0.005) return `不到 ${formatMoney(0.01, price.currency)}`
  return `约 ${formatMoney(cost, price.currency)}`
}

/** token 数直接换算成费用的一句话；没有单价返回空串。 */
export function costText(tokens: number, price: PriceSetting | null): string {
  return formatCost(estimateCost(tokens, price), price)
}

/** 接在 token 估算后面的一小段（含前导逗号）：「，按你设置的单价约 ¥0.06」；没有单价返回空串。 */
export function costSuffix(tokens: number, price: PriceSetting | null): string {
  const text = costText(tokens, price)
  return text ? `，按你设置的单价${text}` : ''
}
