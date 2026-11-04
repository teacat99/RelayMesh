import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import {
  SIDEBAR_GROUPS_OPEN_KEY,
  groupEntryActive,
  groupsToggleLabel,
  readSidebarGroupsOpen,
  writeSidebarGroupsOpen,
} from './sidebarGroupsFold'
import { SHELL_HINT_KEY, SIDEBAR_GROUP_ROWS_KEY } from './shellHints'

/** 内存里的假存储：记录写了几次，方便断言「内容没变不写」。 */
function fakeStorage(initial?: string) {
  const data = new Map<string, string>()
  if (initial !== undefined) data.set(SIDEBAR_GROUPS_OPEN_KEY, initial)
  const store = {
    writes: 0,
    getItem: (k: string) => data.get(k) ?? null,
    setItem: (k: string, v: string) => {
      store.writes++
      data.set(k, v)
    },
    raw: () => data.get(SIDEBAR_GROUPS_OPEN_KEY),
  }
  return store
}

/** 单测是编译到缓存目录里跑的，不能用 import.meta.url 找源码；从当前目录往 frontend/src 找。 */
function srcDir(): string {
  for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
    if (existsSync(join(base, 'lib', 'sidebarGroupsFold.test.ts'))) return base
  }
  throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
}
const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

describe('侧栏「群聊」折叠（#278）：记忆的读写，默认折叠', () => {
  it('没有记忆、记的值不对、存储不可用：都是折叠', () => {
    assert.equal(readSidebarGroupsOpen(fakeStorage()), false, '没有记忆 = 默认折叠')
    assert.equal(readSidebarGroupsOpen(fakeStorage('0')), false)
    assert.equal(readSidebarGroupsOpen(fakeStorage('')), false)
    assert.equal(readSidebarGroupsOpen(fakeStorage('true')), false, '只认「1」，别的值当脏数据')
    assert.equal(readSidebarGroupsOpen(fakeStorage('yes')), false)
    assert.equal(readSidebarGroupsOpen(null), false, '隐私模式 / 被禁用拿不到存储')
    const throwing = {
      getItem: () => {
        throw new Error('denied')
      },
      setItem: () => {},
    }
    assert.equal(readSidebarGroupsOpen(throwing), false, '读存储抛错也不影响侧栏')
  })

  it('只有明确记下「1」才是展开', () => {
    assert.equal(readSidebarGroupsOpen(fakeStorage('1')), true)
  })

  it('展开 → 折叠 → 展开：每次变化都记下来，读出来与最后一次一致', () => {
    const s = fakeStorage()
    writeSidebarGroupsOpen(true, s)
    assert.equal(s.raw(), '1')
    assert.equal(readSidebarGroupsOpen(s), true)
    writeSidebarGroupsOpen(false, s)
    assert.equal(s.raw(), '0')
    assert.equal(readSidebarGroupsOpen(s), false)
    writeSidebarGroupsOpen(true, s)
    assert.equal(readSidebarGroupsOpen(s), true)
    assert.equal(s.writes, 3)
  })

  it('和已经记着的一样就不写存储（没有记忆时写「折叠」也不写：没有记忆本来就是折叠）', () => {
    const s = fakeStorage()
    writeSidebarGroupsOpen(false, s)
    assert.equal(s.writes, 0, '默认就是折叠，不必为了记「折叠」写一条')
    writeSidebarGroupsOpen(true, s)
    writeSidebarGroupsOpen(true, s)
    assert.equal(s.writes, 1)
    const stored = fakeStorage('1')
    writeSidebarGroupsOpen(true, stored)
    assert.equal(stored.writes, 0)
  })

  it('存储不可用 / 写入抛错：不抛、不影响页面（记不住就下次回到默认折叠）', () => {
    assert.doesNotThrow(() => writeSidebarGroupsOpen(true, null))
    const full = {
      getItem: () => null,
      setItem: () => {
        throw new Error('QuotaExceededError')
      },
    }
    assert.doesNotThrow(() => writeSidebarGroupsOpen(true, full))
  })

  it('与别的侧栏记忆用不同的键（互不干扰）', () => {
    assert.notEqual(SIDEBAR_GROUPS_OPEN_KEY, SIDEBAR_GROUP_ROWS_KEY)
    assert.notEqual(SIDEBAR_GROUPS_OPEN_KEY, SHELL_HINT_KEY)
    assert.ok(SIDEBAR_GROUPS_OPEN_KEY.startsWith('relaymesh_'), '沿用 relaymesh_ 前缀')
  })
})

describe('侧栏「群聊」折叠（#278）：总入口的高亮与按钮名字', () => {
  it('在群聊总页：总入口高亮，与展开 / 折叠无关', () => {
    assert.equal(groupEntryActive({ onGroupPage: true, activeGroupId: '', open: true }), true)
    assert.equal(groupEntryActive({ onGroupPage: true, activeGroupId: '', open: false }), true)
  })

  it('在某个群的页面：展开时由列表里那一行高亮；折叠时看不到那一行，由总入口高亮', () => {
    assert.equal(groupEntryActive({ onGroupPage: true, activeGroupId: 'g1', open: true }), false)
    assert.equal(groupEntryActive({ onGroupPage: true, activeGroupId: 'g1', open: false }), true)
  })

  it('不在群聊的任何页面：不高亮', () => {
    for (const open of [true, false]) {
      for (const activeGroupId of ['', 'g1']) assert.equal(groupEntryActive({ onGroupPage: false, activeGroupId, open }), false)
    }
  })

  it('折叠按钮的名字：展开说「折叠」、折叠说「展开」、没有群时说明点不了', () => {
    assert.equal(groupsToggleLabel({ open: false, empty: false }), '展开群聊列表')
    assert.equal(groupsToggleLabel({ open: true, empty: false }), '折叠群聊列表')
    assert.equal(groupsToggleLabel({ open: false, empty: true }), '还没有群聊')
    assert.equal(groupsToggleLabel({ open: true, empty: true }), '还没有群聊')
  })
})

describe('侧栏「群聊」折叠（#278）：接线（组件不进单测，钉住关键点）', () => {
  const side = read('components/sidebar/SidebarGroups.vue')
  const tpl = side.slice(side.indexOf('<template>'))

  it('初始状态读记忆（没有记忆 = 折叠），点按钮改状态并记下', () => {
    assert.ok(/const expanded = ref\(readSidebarGroupsOpen\(\)\)/.test(side), '挂载时读一次，默认折叠由 readSidebarGroupsOpen 保证')
    assert.ok(/expanded\.value = !expanded\.value\s*\n\s*writeSidebarGroupsOpen\(expanded\.value\)/.test(side), '切换之后要记下')
  })

  it('折叠按钮是总入口旁边独立的一个 button（不嵌套在入口按钮里），带 aria-expanded / 名字 / 测试标识', () => {
    const entryStart = tpl.indexOf('data-testid="sidebar-group-entry"')
    const entryEnd = tpl.indexOf('</button>', entryStart)
    assert.ok(entryStart > 0 && entryEnd > entryStart)
    const entryInner = tpl.slice(entryStart, entryEnd)
    assert.ok(!entryInner.includes('<button') && !entryInner.includes('sidebar-groups-toggle'), '入口按钮里不能再套一个按钮（嵌套 button 是无效 HTML）')
    assert.ok(tpl.indexOf('data-testid="sidebar-groups-toggle"') > entryEnd, '折叠按钮在入口按钮之后')
    assert.ok(/:aria-expanded="expanded && !empty"/.test(tpl), '读屏要知道展开 / 折叠')
    assert.ok(/:aria-label="toggleLabel"/.test(tpl) && /:title="toggleLabel"/.test(tpl), '按钮没有文字，名字走 toggleLabel')
    assert.ok(/:disabled="empty"/.test(tpl), '没有群时置灰')
    assert.ok(/@click="toggle"/.test(tpl))
    assert.equal((tpl.match(/<button/g) ?? []).length, (tpl.match(/<\/button>/g) ?? []).length, 'button 标签成对')
  })

  it('折叠时群列表不画；展开时才有 aria-controls 指向它', () => {
    assert.ok(/<ul v-if="expanded && shown\.length" id="sidebar-group-list"/.test(tpl), '列表只在展开时画')
    assert.ok(/:aria-controls="expanded && shown\.length \? 'sidebar-group-list' : undefined"/.test(tpl), '列表不在 DOM 里时不能指向它')
  })

  it('加载占位（骨架行）只在展开时画；取到 / 取失败仍不占位', () => {
    assert.ok(/const reservedRows = computed\(\(\) => \(!expanded\.value \|\| groups\.loaded \|\| groups\.error \? 0 : rowsHint\)\)/.test(side))
    assert.ok(/v-if="reservedRows > 0 && !shown\.length"/.test(tpl), '骨架的显示条件不变（仍由 reservedRows 控制）')
  })

  it('未读 / @我 总角标在总入口那一行上（折叠时也看得到），不在群列表里', () => {
    const listStart = tpl.indexOf('id="sidebar-group-list"')
    assert.ok(listStart > 0)
    for (const id of ['sidebar-group-mentioned', 'sidebar-group-unread']) {
      const at = tpl.indexOf(`data-testid="${id}"`)
      assert.ok(at > 0 && at < listStart, `${id} 在列表之前（属于总入口）`)
    }
    assert.ok(/groups\.totals\.unread/.test(side) && /groups\.totals\.mentioned/.test(tpl), '角标来自整个群聊的合计')
  })

  it('折叠时仍然取群（总角标要用）', () => {
    assert.ok(/onMounted\(\(\) => void groups\.load\(\)\)/.test(side), '不能因为折叠就不取群，否则折叠时总角标不准')
  })

  it('总入口高亮走 groupEntryActive（折叠时在某个群的页面也要有「当前位置」提示）', () => {
    assert.ok(/groupEntryActive\(\{ onGroupPage: active\.value, activeGroupId: activeId\.value, open: expanded\.value \}\)/.test(side))
    assert.ok(/entryActive \? 'border-primary\/30 bg-primary\/10 text-foreground'/.test(tpl))
  })

  it('图标转动与手机触控：箭头带 motion-reduce，按钮在粗指针设备上放大', () => {
    assert.ok(/transition-transform motion-reduce:transition-none/.test(tpl), '尊重「减少动态效果」')
    assert.ok(/pointer-coarse:w-11/.test(tpl), '触屏上按钮宽 44px')
  })
})
