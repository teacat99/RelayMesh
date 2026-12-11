// 侧栏未读摘要的重取调度（#346 生产卡顿）。
//
// 背景：侧栏要显示各会话的未读数，由 conversation_updated / conversation_changed 事件触发重取。原先的做法是：
// 任何一个被关注的会话来了一条事件，就把「所有被关注的会话」（侧栏可见的十几到二十几个）整批重取一遍，
// 侧栏的顺序随会话活动变化时（关注列表的字符串变了）也整批重取。服务端为每个会话要合并六路消息流，
// 一次摘要请求就是几百条查询、读几十 MB——一条事件被放大了十几倍。
//
// 现在：事件点名了谁，就只重取谁；顺序变化时只重取「新出现」的会话；整批重取只留给「第一次关注」与「实时流重连」
// 这两种确实不知道谁变了的场合。同一段防抖时间里的多个请求合并成一次，「整批」吞掉「个别」。
//
// 本文件是纯逻辑（计时器与取数函数可注入，便于单测）；接线在 stores/chat.ts。

export interface SummaryQueueOptions {
  /** 当前被关注的会话（工作流编号）。 */
  watched: () => string[]
  /** 真正去取这批会话的未读数。 */
  fetch: (ids: string[]) => Promise<void>
  /** 可注入的计时器，测试里用假的。 */
  setTimer?: (fn: () => void, ms: number) => unknown
  clearTimer?: (handle: unknown) => void
}

export class SummaryQueue {
  private all = false
  private readonly ids = new Set<string>()
  private timer: unknown = null
  private readonly opts: SummaryQueueOptions

  constructor(opts: SummaryQueueOptions) {
    this.opts = opts
  }

  /** 整批重取所有关注的会话（刚开始关注 / 实时流重连：不知道谁变了）。 */
  scheduleAll(delayMs = 400): void {
    this.all = true
    this.arm(delayMs)
  }

  /** 只重取这几个会话；已经排了「整批」时不必再记。 */
  scheduleFor(ids: string | string[], delayMs = 400): void {
    if (!this.all) for (const id of Array.isArray(ids) ? ids : [ids]) this.ids.add(id)
    this.arm(delayMs)
  }

  /** 丢掉还没发出的请求（组件卸载 / 测试收尾）。 */
  cancel(): void {
    this.clear()
    this.all = false
    this.ids.clear()
  }

  private clear(): void {
    if (this.timer === null) return
    ;(this.opts.clearTimer ?? ((h: unknown) => clearTimeout(h as ReturnType<typeof setTimeout>)))(this.timer)
    this.timer = null
  }

  private arm(delayMs: number): void {
    this.clear()
    const set = this.opts.setTimer ?? ((fn: () => void, ms: number) => setTimeout(fn, ms))
    this.timer = set(() => {
      this.timer = null
      void this.fire()
    }, delayMs)
  }

  private async fire(): Promise<void> {
    const watched = this.opts.watched()
    const ids = this.all ? watched : watched.filter(w => this.ids.has(w))
    this.all = false
    this.ids.clear()
    if (ids.length === 0) return
    await this.opts.fetch(ids)
  }
}

export interface WatchPlan {
  /** 新的关注列表（去重、去空）。 */
  watched: string[]
  /** 之前没关注、现在新出现的。 */
  added: string[]
  /** 之前什么都没关注：第一次关注，整批取。 */
  first: boolean
}

/** 关注列表变了：算出新的列表与「新出现」的会话。顺序变化、会话被移出都不算新增。 */
export function planWatch(prev: readonly string[], next: readonly string[]): WatchPlan {
  const watched = [...new Set(next.filter(Boolean))]
  const known = new Set(prev)
  return { watched, added: watched.filter(id => !known.has(id)), first: known.size === 0 }
}
