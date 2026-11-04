// 侧栏手动顺序的 REST 封装（对应 internal/api/sidebar_order.go）：整张键表读写，带 base_version 的乐观并发。
// 顺序存在服务端（多设备一致）；怎么排、怎么移动、怎么重放见 lib/sidebarOrder.ts，同步状态机见 lib/sidebarOrderSync.ts。

import { api } from './client'
import { SidebarOrderConflict, type SidebarOrderState, type SidebarOrderTransport } from '../lib/sidebarOrderSync'

interface OrderEnvelope {
  order?: unknown
}

/** 把响应里的 order 整理成确定的形状：版本是非负整数，键表只留字符串。 */
export function normalizeOrder(raw: unknown): SidebarOrderState {
  const o = (raw ?? {}) as { version?: unknown; keys?: unknown }
  const version = typeof o.version === 'number' && Number.isFinite(o.version) && o.version >= 0 ? Math.floor(o.version) : 0
  const keys = Array.isArray(o.keys) ? o.keys.filter((k): k is string => typeof k === 'string') : []
  return { version, keys }
}

export const sidebarOrderApi: SidebarOrderTransport = {
  async get(): Promise<SidebarOrderState> {
    const res = await api.get<OrderEnvelope>('/ui/sidebar-order')
    return normalizeOrder(res.data?.order)
  },

  /** 整表替换。baseVersion 与服务器当前版本不一致时抛 SidebarOrderConflict（带服务器当前的键表供重放）。 */
  async put(baseVersion: number, keys: string[]): Promise<SidebarOrderState> {
    try {
      const res = await api.put<OrderEnvelope>('/ui/sidebar-order', { base_version: baseVersion, keys })
      return normalizeOrder(res.data?.order)
    } catch (err) {
      const e = err as { response?: { status?: number; data?: OrderEnvelope } }
      if (e?.response?.status === 409 && e.response.data?.order) {
        throw new SidebarOrderConflict(normalizeOrder(e.response.data.order))
      }
      throw err
    }
  },
}
