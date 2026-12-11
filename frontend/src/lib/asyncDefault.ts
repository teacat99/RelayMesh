// 设置页「异步对话：汇报默认不阻塞」开关（#369 / E1，Q303 a）：取值规整与文案。纯函数，便于单测。
//
// 背景：异步对话已生效的工作流里，智能体用 interactive_feedback 汇报时没写 wait，Hub 按「不阻塞的通知」发布
// （回执头有 wait_default 说明）——智能体不会因为一次汇报停下来空等。这个开关是它的退路：关掉就回到
// 「没写 wait 一律阻塞等回复」；显式写了 wait:true / wait:false 的、同步对话里的汇报都不受它影响。
// 对应 Go 端 store.GlobalAppSettings.AsyncDefaultNonBlocking（JSON 键 asyncDefaultNonBlocking，缺省 = 开）。

export const ASYNC_DEFAULT_KEY = 'asyncDefaultNonBlocking'

/** 设置里只会出现的形状：没存过是 undefined（服务端不带这个键），存过是布尔。 */
export interface AsyncDefaultSettingsLike {
  asyncDefaultNonBlocking?: boolean | null
}

/**
 * 开关是否开着。没存过（缺失 / null / 不是布尔）按开——这是新默认；只有明确存了 false 才是关。
 * 注意不能写成 `!!v`：缺失不等于 false。
 */
export function asyncDefaultOn(settings: AsyncDefaultSettingsLike | null | undefined): boolean {
  const v = settings?.[ASYNC_DEFAULT_KEY]
  return v !== false
}

export const ASYNC_DEFAULT_TITLE = '异步对话下，智能体汇报默认不阻塞'

/** 开关下面的说明：开着时说清楚做了什么、不影响什么；关着时说清楚回到了什么样子。 */
export function asyncDefaultExplain(on: boolean): string {
  if (on) {
    return (
      '已生效异步对话的工作流里，智能体用 interactive_feedback 汇报时如果没写 wait，会按「不阻塞的通知」发布，' +
      '智能体继续干活，不会停下来空等；你的回复会进它的收件箱。需要你批准的事（部署、推送、删数据、改凭据）不靠通知，' +
      '智能体要发确认卡。显式写了 wait:true 的汇报仍然阻塞等你回复，同步对话也不受影响。'
    )
  }
  return (
    '已关闭：没写 wait 的 interactive_feedback 汇报回到一律阻塞等你回复（和这项改动之前一样）。' +
    '智能体仍可显式写 wait:false 发不阻塞的通知。想让智能体少空等，把它打开。'
  )
}
