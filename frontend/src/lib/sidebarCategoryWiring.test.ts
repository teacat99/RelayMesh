// 运行：pnpm --dir frontend run test:unit
// 侧栏改版（#403，用户 #20850）的接线与样式防线：组件不进单测，这里把几个「改了就会悄悄坏」的关键点钉死——
//  - 侧栏只有一个会话分类（没有筛选芯片），群聊 / 项目是第二、第三个分类，点分类格只换列表、不跳页；
//  - 手机抽屉宽度 80%（封顶 26rem）；
//  - 窄屏 / 触屏（compact）与低屏（low）只隐藏约定的那几样，状态、未读、重点通知、Agent 小圆点、待答复的倒计时与取消不隐藏。
// 真实的版面（标题至少可见几个字、没有横向溢出、四种屏幕）由浏览器 e2e `sidebar-categories` 量。
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'

function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'sidebarCategoryWiring.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')
const count = (text: string, needle: string) => text.split(needle).length - 1

const SIDEBAR = read('components/AppSidebar.vue')
const BAR = read('components/sidebar/SidebarCategoryBar.vue')
const GROUPS = read('components/sidebar/SidebarGroups.vue')
const PROJECTS = read('components/sidebar/SidebarProjects.vue')
const CARD = read('components/sidebar/SidebarItemCard.vue')
const CSS = read('assets/globals.css')
const sidebarTpl = SIDEBAR.slice(SIDEBAR.indexOf('<template>'))

describe('侧栏：只有一个会话分类，没有筛选芯片（#403）', () => {
  it('筛选芯片与 filterType 都没有了', () => {
    assert.ok(!/filterType/.test(SIDEBAR), '不能再有 filterType')
    assert.ok(!/sidebar-filter-/.test(SIDEBAR), '不能再有 sidebar-filter-* 芯片')
    for (const label of ['待处理', '托管自驾', '已归档']) assert.ok(!new RegExp(`label: '${label}'`).test(SIDEBAR), `芯片「${label}」没了`)
  })

  it('会话列表 = 所有未归档的会话与工单；已归档的不进列表，入口在列表尾部', () => {
    assert.ok(/if \(item\.type === 'feedback' && item\.status === 'archived'\) return false/.test(SIDEBAR), '已归档不进日常列表')
    assert.ok(/data-testid="sidebar-archive-link"[\s\S]{0,200}@click="handleOpenArchive"|@click="handleOpenArchive"[\s\S]{0,400}data-testid="sidebar-archive-link"/.test(sidebarTpl), '尾部有「已归档的会话」入口，走与底部归档图标同一个处理')
    assert.ok(sidebarTpl.indexOf('data-testid="sidebar-archive-link"') > sidebarTpl.indexOf('data-testid="sidebar-list"'), '入口在会话列表的滚动区里（列表尾部）')
    assert.ok(!/status === 'archived' \? '取消归档'|unarchiveSession/.test(SIDEBAR), '侧栏列表里没有已归档的行，右键菜单只剩「归档」；取消归档在归档库里做')
  })

  it('整理（拖动排序）只在会话分类、没有搜索时可用', () => {
    assert.ok(/const canReorder = computed\(\(\) => orderStore\.active && category\.value === 'sessions' && !searchQuery\.value\.trim\(\)\)/.test(SIDEBAR))
  })
})

describe('侧栏：分类栏与列表切换（#403）', () => {
  it('分类栏在任务清单入口之前，任务清单不是分类而是下面一行紧凑入口', () => {
    const bar = sidebarTpl.indexOf('<SidebarCategoryBar v-model="category" />')
    const work = sidebarTpl.indexOf('data-testid="sidebar-work-entry"')
    assert.ok(bar > 0 && work > bar, '分类栏在前、任务清单入口在后')
    assert.ok(!/SidebarSessions/.test(SIDEBAR), '原来的「会话」导航入口没了（由分类栏取代）')
  })

  it('分类是侧栏自己的浏览状态：初值与路由对齐，路由名变了再对齐，点分类格不碰路由', () => {
    assert.ok(/const category = ref<SidebarCategory>\(categoryForRoute\(route\.name\)\)/.test(SIDEBAR))
    assert.ok(/watch\(\s*\(\) => route\.name,\s*name => \{\s*category\.value = categoryForRoute\(name\)/.test(SIDEBAR))
    assert.ok(!/useRouter|router\.|\$router/.test(BAR), '分类栏组件不能碰路由（点一格只换列表）')
    assert.ok(/emit\('update:modelValue', c\.id\)/.test(BAR))
    assert.ok(!/closeMobile|navigate/.test(BAR), '点分类格不收抽屉')
  })

  it('三格来自 SIDEBAR_CATEGORIES（会话 / 群聊 / 项目），带 aria-pressed 与按分类命名的测试标识', () => {
    assert.ok(/v-for="c in SIDEBAR_CATEGORIES"/.test(BAR))
    assert.ok(/:aria-pressed="modelValue === c\.id"/.test(BAR))
    assert.ok(/:data-testid="`sidebar-category-\$\{c\.id\}`"/.test(BAR))
  })

  it('群聊格带未读 / @我 角标（沿用原来的测试标识），极窄时文字让位给图标与角标', () => {
    assert.ok(/data-testid="sidebar-group-mentioned"/.test(BAR) && /data-testid="sidebar-group-unread"/.test(BAR))
    assert.ok(/groupsBadge\(groups\.totals\)/.test(BAR))
    assert.ok(/@max-\[13\.5rem\]:hidden/.test(BAR) && /@container/.test(BAR), '分类栏内宽不足 13.5rem 时只留图标和角标（平板 16rem 侧栏的内宽约 230px，仍显示文字）')
    assert.ok(/onMounted\(\(\) => void groups\.load\(\)\)/.test(BAR), '不论当前在哪个分类，群的数据都要取（总角标要用）')
  })

  it('会话列表用 v-show（切走再切回来，滚动位置还在）；群聊 / 项目列表在同一块位置，搜索词传进去', () => {
    assert.ok(/v-show="category === 'sessions'" ref="listWrapper"/.test(sidebarTpl))
    assert.ok(/v-if="category !== 'sessions'"[\s\S]{0,200}data-testid="sidebar-category-list"/.test(sidebarTpl))
    assert.ok(/<SidebarGroups v-if="category === 'groups'" :query="searchQuery" @navigate="emit\('closeMobile'\)" \/>/.test(sidebarTpl))
    assert.ok(/<SidebarProjects v-else :query="searchQuery" @navigate="emit\('closeMobile'\)" \/>/.test(sidebarTpl))
    assert.equal(count(sidebarTpl, '<SidebarGroups'), 1, '群聊列表只在分类列表里出现一次')
    assert.equal(count(sidebarTpl, '<SidebarProjects'), 1, '项目列表只在分类列表里出现一次')
  })

  it('搜索框随分类换占位文字；「整理」按钮在搜索框右边，不再另占一行', () => {
    assert.ok(/:placeholder="searchPlaceholder\(category\)"/.test(sidebarTpl))
    assert.ok(/data-testid="sidebar-search"/.test(sidebarTpl))
    const search = sidebarTpl.indexOf('data-testid="sidebar-search"')
    const reorder = sidebarTpl.indexOf('data-testid="sidebar-reorder-toggle"')
    const row = sidebarTpl.lastIndexOf('class="flex items-center gap-1.5"', search)
    assert.ok(row > 0 && reorder > search, '整理按钮跟在搜索框之后')
    assert.ok(sidebarTpl.indexOf('</button>', reorder) < sidebarTpl.indexOf('data-testid="sidebar-order-unsynced"'), '「顺序未同步」是另起的一行，平时不占高度')
  })

  it('任务清单入口：宽屏完整概览，窄屏只留进行中的数量（一行不换行）', () => {
    assert.ok(/data-testid="sidebar-work-summary"[^>]*>\{\{ workSummary \}\}/.test(sidebarTpl) && /compact:hidden" data-testid="sidebar-work-summary"/.test(sidebarTpl), '完整概览在 compact 下隐藏')
    assert.ok(/hidden[^"]*compact:inline" data-testid="sidebar-work-summary-compact"/.test(sidebarTpl), '窄屏版只在 compact 下显示')
    assert.ok(/const workSummaryCompact = computed\(\(\) => compactWorkSummary\(workStore\.globalCounts\)\)/.test(SIDEBAR))
  })
})

describe('侧栏：群聊 / 项目分类下的列表（#403）', () => {
  it('群聊：所有未归档的群（不再只露 5 个），没有折叠；总入口一行「全部群聊」进群聊页，群行进具体的群', () => {
    assert.ok(/visibleGroups\(groups\.list, props\.query\)/.test(GROUPS))
    assert.ok(!/MAX_SHOWN|slice\(0, /.test(GROUPS), '不再截成 5 个')
    assert.ok(!/expanded|sidebar-groups-toggle|readSidebarGroupsOpen/.test(GROUPS), '折叠按钮没了（群列表现在是一个分类）')
    assert.ok(/router\.push\(\{ name: 'group' \}\)/.test(GROUPS) && /router\.push\(\{ name: 'group', params: \{ groupId: id \} \}\)/.test(GROUPS))
    assert.ok(/data-testid="sidebar-group-entry"/.test(GROUPS) && /data-testid="sidebar-group-item"/.test(GROUPS))
    assert.ok(/emit\('navigate'\)/.test(GROUPS), '进了页面手机上收抽屉')
  })

  it('项目：所有未归档的项目；总入口一行「全部项目」进项目页，项目行进具体的项目；没数据时取一次', () => {
    assert.ok(/visibleProjects\(store\.list, props\.query\)/.test(PROJECTS))
    assert.ok(/router\.push\(\{ name: 'projects' \}\)/.test(PROJECTS) && /router\.push\(\{ name: 'projects', params: \{ projectId: String\(id\) \} \}\)/.test(PROJECTS))
    assert.ok(/data-testid="sidebar-project-entry"/.test(PROJECTS) && /data-testid="sidebar-project-item"/.test(PROJECTS))
    assert.ok(/if \(!store\.loaded && !store\.loading\) void store\.loadList\(\)/.test(PROJECTS))
    assert.ok(/emit\('navigate'\)/.test(PROJECTS))
  })

  it('两种行都沿用会话卡的选中态，手机上标题放宽到两行', () => {
    for (const [name, src] of [['群聊', GROUPS], ['项目', PROJECTS]] as const) {
      assert.ok(src.includes('border-border/90 bg-muted/85 dark:bg-muted/65 shadow-inner ring-1 ring-primary/30 border-l-[3.5px] border-l-primary'), `${name}行的选中态与会话卡一致`)
      assert.ok(src.includes('compact:line-clamp-2 compact:whitespace-normal compact:break-words'), `${name}行的标题在 compact 下最多两行`)
    }
  })
})

describe('侧栏：手机抽屉宽度 80%（#403）', () => {
  it('手机 min(80vw, 26rem)，桌面仍由 globals.css 的固定宽度接管', () => {
    assert.ok(sidebarTpl.includes("'w-[80vw] max-w-[26rem] md:max-w-none'"))
    assert.ok(!sidebarTpl.includes('w-[85vw]'), '原来的 85vw / 18rem 没了')
    assert.ok(/@media \(min-width: 768px\) \{\s*\.sidebar-container \{\s*width: 16rem !important/.test(CSS), '桌面宽度不动')
  })
})

describe('侧栏会话卡：窄屏 / 触屏（compact）与低屏（low）的精简（#403）', () => {
  it('两档的条件写在 globals.css 里，compact 在 low 之前（两档同时命中时 low 优先）', () => {
    // compact 的「或」是两段 @media：写成 `(@media (a), (b))` 简写会被 Tailwind 把逗号当成两个变体拆开，生成无效 CSS
    const compact = CSS.search(/@custom-variant compact \{\s*@media \(max-width: 767px\) \{\s*@slot;\s*\}\s*@media \(pointer: coarse\) \{\s*@slot;\s*\}\s*\}/)
    const low = CSS.indexOf('@custom-variant low (@media (max-height: 559px));')
    assert.ok(compact >= 0, 'compact = 视口宽 < 768px 或粗指针')
    assert.ok(low > compact, 'low 在 compact 之后')
    assert.ok(!CSS.includes('@custom-variant compact (@media'), 'compact 不能用带逗号的简写')
  })

  it('compact 的条件与侧栏里 JS 的「手机 / 粗指针」判断一致（整理按钮据此出现）', () => {
    assert.ok(/window\.innerWidth < 768 \|\| !!window\.matchMedia\?\.\('\(pointer: coarse\)'\)\.matches/.test(SIDEBAR))
  })

  it('compact 只隐藏四样：完成计时、「N 轮」、待接取徽标、提交哈希；状态、未读、重点通知、Agent 圆点、待答复倒计时与取消都留着', () => {
    assert.equal(count(CARD, 'compact:hidden'), 4)
    for (const hidden of [
      /variant="chip"\s+class="compact:hidden"/,
      /data-testid="sidebar-rounds"|text-\[9px\] px-1 py-0 rounded-2xs bg-muted\/80 text-muted-foreground font-mono compact:hidden/,
      /<SidebarOfferedBadge v-if="offered" class="compact:hidden"/,
      /bg-muted\/60 text-foreground\/70 compact:hidden"/
    ]) assert.match(CARD, hidden)
    // 留着的几样：它们所在的标签上不能有任何 hidden 变体
    for (const id of ['sidebar-status', 'sidebar-unread', 'sidebar-key-notice', 'sidebar-timer', 'sidebar-title', 'sidebar-card']) {
      const at = CARD.indexOf(`data-testid="${id}"`)
      if (at < 0) continue // sidebar-timer 在 SidebarItemTimer 里
      const tagStart = CARD.lastIndexOf('<', at)
      const tagEnd = CARD.indexOf('>', at)
      assert.ok(!/(compact|low):hidden/.test(CARD.slice(tagStart, tagEnd)), `${id} 不能被精简掉`)
    }
    assert.ok(/<AgentStateDot v-if="item\.type === 'feedback' && item\.workflow_id" :workflow-id="item\.workflow_id" \/>/.test(CARD), 'Agent 小圆点没有被包进隐藏容器')
    assert.ok(/@click\.stop="emit\('cancel', item\.id\)"/.test(CARD), '待答复卡的取消按钮还在')
  })

  it('low 再隐藏三处：摘要行（两个分支）与目录名；内边距逐档收紧', () => {
    assert.equal(count(CARD, 'low:hidden'), 3)
    assert.ok(/leading-snug mb-1 low:hidden"/.test(CARD) && /font-mono mb-1 low:hidden"/.test(CARD), '摘要行两个分支')
    assert.ok(/max-w-\[130px\] flex items-center gap-1 low:hidden"/.test(CARD), '目录名')
    assert.ok(/low:justify-end/.test(CARD), '目录名隐藏后时间靠右')
    assert.ok(CARD.includes('class="p-2.5 compact:p-2 low:p-1.5 rounded-xs border'), '内边距 10px → 8px → 6px')
  })

  it('compact 下标题最多两行、标题行允许换行（芯片落到第二行）；整理模式的左边距在两档里也要留着', () => {
    assert.ok(/compact:flex-wrap compact:gap-y-1/.test(CARD))
    assert.ok(/class="text-xs truncate font-mono compact:line-clamp-2 compact:whitespace-normal compact:break-words"/.test(CARD))
    assert.ok(/'pl-8 compact:pl-8 low:pl-8'/.test(CARD), '变体里的 p-2 / p-1.5 会盖掉 pl-8，把手的位置要在各档里重申')
  })

  it('低高度（手机横屏 360px 高）里侧栏上方的「头部」要收紧，把高度还给会话列表：抽屉头矮一点、任务入口 / 分类条 / 搜索 / 底部工具栏的内边距收一档', () => {
    assert.ok(/h-14 low:max-md:h-11 px-3\.5 border-b/.test(SIDEBAR), '抽屉头 56px → 44px；只在宽 < 768 的抽屉里矮，常驻侧栏要与主区顶栏对齐')
    assert.ok(/px-2\.5 pt-1\.5 low:pt-1"/.test(SIDEBAR) && /py-1\.5 low:py-1 rounded-sm border text-xs/.test(SIDEBAR), '任务清单入口')
    assert.ok(/p-2\.5 low:py-1\.5 border-b border-border\/60 space-y-1\.5/.test(SIDEBAR), '搜索行（只收上下，左右与别的行对齐）')
    assert.ok(/p-2 low:py-1 border-t border-border\/60/.test(SIDEBAR), '底部工具栏')
    assert.ok(/px-2\.5 pt-2\.5 low:pt-1\.5" data-testid="sidebar-categories"/.test(BAR), '分类条')
  })

  it('折叠屏外屏等视口宽 < 319px（抽屉 224px）：底部工具栏的按钮组允许折成两行、不横向溢出；320px 及以上照旧一行', () => {
    assert.ok(/flex items-center gap-1 max-\[319px\]:min-w-0 max-\[319px\]:flex-wrap max-\[319px\]:justify-end/.test(SIDEBAR))
  })

  it('分类格上的角标盖在格子右上角（不占版面宽度）、文字写成「@N」：「群聊」在手机抽屉 / 平板侧栏的 1/3 宽里不会被挤成一个字', () => {
    assert.equal(count(BAR, 'absolute -top-2 right-0.5 rounded-full'), 2, '「@N」与未读数两种角标都盖在角上')
    assert.ok(/class="relative flex min-w-0 cursor-pointer items-center justify-center/.test(BAR), '格子是定位参照')
    assert.ok(/text: `@\$\{capCount\(totals\.mentioned\)\}`/.test(read('lib/sidebarCategory.ts')))
    assert.ok(!/@我/.test(BAR.replace(/<!--[\s\S]*?-->/g, '').replace(/\/\/.*$/gm, '').replace(/title="[^"]*"/g, '').replace(/`[^`]*`/g, '')), '分类格里不再写完整的「@我 N」')
  })

  it('时间写法与群聊行共用 formatSidebarTime，卡里不再有自己的一份', () => {
    assert.ok(/import \{ formatSidebarTime \} from '..\/..\/lib\/sidebarTime'/.test(CARD))
    assert.ok(!/function formatTime|from 'dayjs'/.test(CARD))
  })
})
