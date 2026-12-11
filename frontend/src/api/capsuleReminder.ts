// 恢复胶囊主动提醒（#348）的 REST 封装（对应 internal/api/capsule_reminder.go）：设置页的实时清单、单个会话的判定、
// 「稍后提醒 / 今天不再提醒」、「提醒智能体」与单个会话的覆盖。全局配置走通知偏好（notifyApi.updatePrefs 的 capsule 字段）。
// 判定的规则在服务端；这里只做请求与形状整理（整理逻辑在 lib/capsuleReminder.ts）。

import { api } from './client'
import {
  normalizeReminderList,
  normalizeReminderView,
  type CapsuleReminderView,
  type SnoozeOption,
  snoozeBody,
} from '../lib/capsuleReminder'
import type { CapsuleLimits, CapsuleOverride, CapsuleSettings } from '../lib/capsuleSettings'

/** 整理时用的出厂默认与取值范围（取自通知偏好里服务端给的值）。 */
export interface CapsuleContext {
  defaults: CapsuleSettings
  limits: CapsuleLimits
}

export interface ReminderList {
  items: CapsuleReminderView[]
  /** 全局总开关此刻是否开着。 */
  enabled: boolean
  /** 清单覆盖最近几天活跃的会话。 */
  windowDays: number
  /** 服务端的「现在」（毫秒）；取不到为 null，调用方退回本机时间。 */
  nowMs: number | null
}

export interface ReminderResult {
  /** 操作之后这个会话此刻的判定；服务端没带（或解析不了）时为 null。 */
  reminder: CapsuleReminderView | null
  nowMs: number | null
  /** 提醒智能体时：session = 已送进当前会话，queued = 已排队等智能体下次来取。 */
  delivered: string
}

function toResult(data: unknown, ctx: CapsuleContext): ReminderResult {
  const d = (data && typeof data === 'object' ? data : {}) as Record<string, unknown>
  const now = typeof d.now === 'string' ? Date.parse(d.now) : NaN
  return {
    reminder: normalizeReminderView(d.reminder, ctx.defaults, ctx.limits),
    nowMs: Number.isFinite(now) ? now : null,
    delivered: typeof d.delivered === 'string' ? d.delivered : '',
  }
}

const wfPath = (wf: string) => `/workflows/${encodeURIComponent(wf)}/capsule-reminder`

export const capsuleReminderApi = {
  /** 设置页的实时清单（重 GET，走抗压层的分道）。 */
  async list(ctx: CapsuleContext): Promise<ReminderList> {
    const res = await api.get('/capsule-reminders')
    return normalizeReminderList(res.data, ctx.defaults, ctx.limits)
  },

  /** 单个会话此刻的判定（轻量，会话页黄条用）。 */
  async get(wf: string, ctx: CapsuleContext): Promise<ReminderResult> {
    const res = await api.get(wfPath(wf))
    return toResult(res.data, ctx)
  },

  /** 稍后提醒 / 今天不再提醒；minutes 为 0（snoozeBody 不产生）表示取消，这里不暴露。 */
  async snooze(wf: string, opt: SnoozeOption, ctx: CapsuleContext): Promise<ReminderResult> {
    const res = await api.post(`${wfPath(wf)}/snooze`, snoozeBody(opt))
    return toResult(res.data, ctx)
  },

  /** 提醒智能体：把提醒作为用户的追加指令交给这个会话的智能体，并让黄条先收起一个冷却周期。 */
  async nudge(wf: string, ctx: CapsuleContext): Promise<ReminderResult> {
    const res = await api.post(`${wfPath(wf)}/nudge`)
    return toResult(res.data, ctx)
  },

  /** 整体替换这个会话的覆盖；空对象等于清除。 */
  async putOverride(wf: string, ov: CapsuleOverride, ctx: CapsuleContext): Promise<ReminderResult> {
    const res = await api.put(`${wfPath(wf)}/override`, ov)
    return toResult(res.data, ctx)
  },

  /** 清除这个会话的覆盖。 */
  async deleteOverride(wf: string, ctx: CapsuleContext): Promise<ReminderResult> {
    const res = await api.delete(`${wfPath(wf)}/override`)
    return toResult(res.data, ctx)
  },
}
