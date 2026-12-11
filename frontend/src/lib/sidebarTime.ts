// 侧栏列表（会话卡、群聊行）上的时间写法：今天只写时分，今年写月日 + 时分，更早写年月日。
// 会话卡原来在组件里自己有一份；群聊行要同样的口径，所以抽到这里，两处共用。
import dayjs from 'dayjs'

/** iso 时间 → 侧栏上的短写法；空、解析不了都返回空串（不画）。now 只给测试用。 */
export function formatSidebarTime(iso: string | undefined | null, now: dayjs.ConfigType = undefined): string {
  if (!iso) return ''
  const d = dayjs(iso)
  if (!d.isValid()) return ''
  const ref = dayjs(now)
  if (d.isSame(ref, 'day')) return d.format('HH:mm')
  if (d.isSame(ref, 'year')) return d.format('MM-DD HH:mm')
  return d.format('YYYY-MM-DD')
}
