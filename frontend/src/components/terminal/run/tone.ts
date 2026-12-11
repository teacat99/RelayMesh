// 「运行」面板里 Cursor SDK「环境与设置」页各个卡片共用的样式常量（与 RunGuiWakePage 里的是同一套视觉）。
import type { Tone } from '@/lib/terminal/guiWake'

/** 带底色的提示框：按语气给边框 / 底色 / 文字上色。 */
export const TONE_BOX: Record<Tone, string> = {
  ok: 'border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300',
  info: 'border-border/70 bg-muted/20 text-foreground',
  warn: 'border-amber-500/50 bg-amber-500/10 text-amber-800 dark:text-amber-300',
  bad: 'border-destructive/50 bg-destructive/10 text-destructive',
}

/** 只给文字上色（标题 / 单项）：红色只落在真有问题的那一项上。 */
export const TONE_TEXT: Record<Tone, string> = {
  ok: 'text-emerald-700 dark:text-emerald-400',
  info: 'text-foreground',
  warn: 'text-amber-700 dark:text-amber-400',
  bad: 'text-destructive',
}

export const FIELD_CLASS =
  'w-full rounded-xs border bg-background px-2 text-xs text-foreground placeholder:text-muted-foreground focus:border-primary focus:outline-none focus:ring-1 focus:ring-primary/30 disabled:opacity-60'

export const LINK_BTN =
  'cursor-pointer text-[11px] text-muted-foreground underline-offset-2 transition-colors hover:text-foreground hover:underline disabled:cursor-not-allowed disabled:opacity-60'

/** 输入框的边框：有问题红色，否则常规。 */
export const borderOf = (bad: string | undefined): string => (bad ? 'border-destructive' : 'border-border/80')

/** 卡片：一组相关信息的容器。 */
export const CARD_CLASS = 'space-y-2.5 rounded-sm border border-border/60 bg-muted/10 px-3 py-2.5'
