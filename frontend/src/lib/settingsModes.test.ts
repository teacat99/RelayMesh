// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import {
  GROUP_STATE_STORAGE_KEY,
  MODE_GROUPS,
  MODE_ORDER,
  groupKey,
  isGroupOpen,
  loadGroupState,
  modeGroup,
  parseGroupState,
  saveGroupState,
  serializeGroupState,
  type ModeGroupId,
  type StorageLike,
} from './settingsModes'

const IDS = Object.keys(MODE_GROUPS) as ModeGroupId[]

describe('分组定义', () => {
  it('四组：共用 / 异步对话 / 同步 1:1（兼容）/ 快捷回复；键与 id 一致，名字不重复', () => {
    assert.deepEqual([...IDS].sort(), ['async', 'quick', 'shared', 'sync'])
    for (const id of IDS) assert.equal(MODE_GROUPS[id].id, id)
    assert.equal(new Set(IDS.map(i => MODE_GROUPS[i].title)).size, IDS.length)
    assert.deepEqual([...MODE_ORDER].sort(), [...IDS].sort())
    assert.equal(modeGroup('async').title, '异步对话')
    assert.equal(modeGroup('sync').title, '同步 1:1（兼容）')
    assert.equal(modeGroup('shared').title, '共用')
  })

  it('只有「同步 1:1」默认折叠，其余默认展开', () => {
    for (const id of IDS) assert.equal(MODE_GROUPS[id].defaultOpen, id !== 'sync', `${id} 的默认展开状态`)
  })

  it('每组都有标签与说明；文案不再用 1:1 年代的「在线」叫法', () => {
    for (const id of IDS) {
      const g = MODE_GROUPS[id]
      assert.ok(g.badge.trim() && g.summary.trim().length > 10, `${id} 缺标签或说明`)
      for (const t of [g.title, g.badge, g.summary]) assert.ok(!t.includes('在线'), `${id} 的文案不该出现「在线」：${t}`)
    }
  })

  it('同步组的说明与服务端行为一致：阻塞等待才用到，异步里显式 wait:true 也走这里', () => {
    const s = MODE_GROUPS.sync.summary
    for (const must of ['阻塞等你回复', 'wait:true', '默认不阻塞', '默认折叠']) assert.ok(s.includes(must), `同步组说明应写明 ${must}`)
    assert.ok(!s.includes('没有影响'), '说「对异步对话没有影响」是不准确的（显式 wait:true 仍走同步等待）')
  })
})

describe('展开状态', () => {
  it('没记录的按分组默认；记录了布尔就听记录的', () => {
    assert.equal(isGroupOpen({}, 'waiting', 'sync'), false)
    assert.equal(isGroupOpen({}, 'waiting', 'async'), true)
    assert.equal(isGroupOpen({ [groupKey('waiting', 'sync')]: true }, 'waiting', 'sync'), true)
    assert.equal(isGroupOpen({ [groupKey('waiting', 'async')]: false }, 'waiting', 'async'), false)
    // 不同页签互不影响
    assert.equal(isGroupOpen({ [groupKey('waiting', 'sync')]: true }, 'prompts', 'sync'), false)
  })

  it('键的形状是 页签.分组', () => {
    assert.equal(groupKey('prompts', 'shared'), 'prompts.shared')
  })

  it('读取兼容：坏 JSON、非对象、非布尔的值一律丢弃', () => {
    for (const raw of [null, undefined, '', 'not json', '[]', '3', '"x"', 'null']) assert.deepEqual(parseGroupState(raw), {}, String(raw))
    assert.deepEqual(parseGroupState('{"a.sync":true,"b.async":false,"c.sync":"yes","d.sync":1,"e.sync":null,"f.sync":{"x":1}}'), { 'a.sync': true, 'b.async': false })
  })

  it('只存与默认不同的项：默认以后改了，没动过的人跟着新默认走', () => {
    const state = {
      [groupKey('waiting', 'sync')]: false, // 与默认相同 → 不存
      [groupKey('waiting', 'async')]: true, // 与默认相同 → 不存
      [groupKey('prompts', 'sync')]: true, // 与默认不同 → 存
      [groupKey('prompts', 'shared')]: false, // 与默认不同 → 存
    }
    assert.deepEqual(JSON.parse(serializeGroupState(state)), { 'prompts.sync': true, 'prompts.shared': false })
    assert.equal(serializeGroupState({}), '{}')
  })

  it('写出再读回，每一组的开合与原来一致', () => {
    const state = { [groupKey('waiting', 'sync')]: true, [groupKey('presets', 'quick')]: false, [groupKey('prompts', 'async')]: true, [groupKey('prompts', 'sync')]: false }
    const back = parseGroupState(serializeGroupState(state))
    for (const scope of ['waiting', 'prompts', 'presets']) {
      for (const id of IDS) assert.equal(isGroupOpen(back, scope, id), isGroupOpen(state, scope, id), `${scope}.${id}`)
    }
  })

  it('页签名里带点也不影响取分组（取最后一段）', () => {
    const state = { [groupKey('a.b', 'sync')]: true, [groupKey('a.b', 'async')]: true }
    assert.deepEqual(JSON.parse(serializeGroupState(state)), { 'a.b.sync': true })
  })

  it('存储：读写走同一个键；没有存储、存储抛错都不影响页面', () => {
    const mem = new Map<string, string>()
    const storage: StorageLike = { getItem: k => mem.get(k) ?? null, setItem: (k, v) => void mem.set(k, v) }
    assert.deepEqual(loadGroupState(storage), {})
    saveGroupState(storage, { 'waiting.sync': true })
    assert.equal(mem.get(GROUP_STATE_STORAGE_KEY), '{"waiting.sync":true}')
    assert.deepEqual(loadGroupState(storage), { 'waiting.sync': true })

    const broken: StorageLike = {
      getItem: () => {
        throw new Error('denied')
      },
      setItem: () => {
        throw new Error('quota')
      },
    }
    assert.deepEqual(loadGroupState(broken), {})
    assert.doesNotThrow(() => saveGroupState(broken, { 'waiting.sync': true }))
    assert.deepEqual(loadGroupState(null), {})
    assert.doesNotThrow(() => saveGroupState(undefined, {}))
  })
})

// 接线：三个页签都用统一的分组外壳，顺序固定（共用 → 异步 → 同步折叠 / 快捷回复 → 同步折叠），
// 同步专属的内容都在「同步」组里，不再裸放在页面顶层。
describe('接线（源码）', () => {
  function srcDir(): string {
    for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
      if (existsSync(join(base, 'lib', 'settingsModes.test.ts'))) return base
    }
    throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
  }
  const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')
  const groups = (src: string) => [...src.matchAll(/<ModeSection\b[^>]*?\bscope="([a-z]+)"[^>]*?\bmode="([a-z]+)"/g)].map(m => `${m[1]}.${m[2]}`)
  const between = (src: string, from: string, to?: string) => {
    const i = src.indexOf(from)
    assert.ok(i >= 0, `找不到 ${from}`)
    const j = to ? src.indexOf(to, i + from.length) : src.length
    assert.ok(j > i, `找不到 ${to}`)
    return src.slice(i, j)
  }
  // 取某一组（页签.分组）的标签起点到下一组标签起点之间的源码；标签的属性可以换行、顺序以 scope 在前 mode 在后为准
  const tagIndex = (src: string, key: string): number => {
    const m = [...src.matchAll(/<ModeSection\b[^>]*?\bscope="([a-z]+)"[^>]*?\bmode="([a-z]+)"/g)].find(x => `${x[1]}.${x[2]}` === key)
    assert.ok(m && m.index !== undefined, `找不到分组 ${key}`)
    return m.index as number
  }
  const part = (src: string, key: string, nextKey?: string): string => src.slice(tagIndex(src, key), nextKey ? tagIndex(src, nextKey) : undefined)

  it('「等待策略」：共用 → 异步对话 → 同步 1:1（折叠）', () => {
    const src = read('components/settings/WaitingSettings.vue')
    assert.deepEqual(groups(src), ['waiting.shared', 'waiting.async', 'waiting.sync'])
    assert.equal((src.match(/<ModeSection\b/g) ?? []).length, (src.match(/<\/ModeSection>/g) ?? []).length, '开闭标签要成对')
    const shared = part(src, 'waiting.shared', 'waiting.async')
    for (const must of ['<InboxSettings />', '<CapsuleReminderSettings />', '<BranchRoutingSettings />', '<UpgradeHoldSettings />', 'Host Name']) assert.ok(shared.includes(must), `共用组应含 ${must}`)
    const asyncPart = part(src, 'waiting.async', 'waiting.sync')
    assert.ok(asyncPart.includes('<AsyncDefaultPref />'))
    const syncPart = part(src, 'waiting.sync')
    for (const must of ['promptWaitOptions', 'waitCountdownOptions', 'maxChecksOptions', 'timeoutOptions']) assert.ok(syncPart.includes(must), `同步组应含 ${must}`)
    for (const own of ['<InboxSettings />', '<CapsuleReminderSettings />', '<AsyncDefaultPref />', '<UpgradeHoldSettings />']) assert.ok(!syncPart.includes(own), `同步组不该含 ${own}`)
  })

  // 用户 #20698：恢复胶囊提醒在「外观与通知」里找不到，要求搬到「等待策略」。同步与异步对话的回执里都会出现 capsule: 行，所以放「共用」组。
  it('恢复胶囊提醒（#394）：在「等待策略」共用组里紧跟「追加指令」，「外观与通知」里不再有；黄条的「设置」直达这里，共用组被折叠着时自动展开', () => {
    const waiting = read('components/settings/WaitingSettings.vue')
    const shared = part(waiting, 'waiting.shared', 'waiting.async')
    const at = shared.indexOf('<CapsuleReminderSettings />')
    assert.ok(at > shared.indexOf('<InboxSettings />'), '应紧跟「追加指令」之后')
    assert.ok(at < shared.indexOf('<BranchRoutingSettings />'), '应在分支请示卡之前')
    assert.match(waiting, /<ModeSection\b[^>]*\bscope="waiting"[^>]*\bmode="shared"[^>]*\bfocus-key="capsule-reminder"/, '共用组要带 focus-key，直达时自动展开')
    assert.match(waiting, /import CapsuleReminderSettings from '\.\/CapsuleReminderSettings\.vue'/)

    const appearance = read('components/settings/AppearanceSettings.vue')
    assert.ok(!appearance.includes('<CapsuleReminderSettings') && !appearance.includes('CapsuleReminderSettings.vue'), '「外观与通知」里不再放恢复胶囊提醒')

    // 会话页黄条的「设置」：先切到等待策略，再请求定位到这一卡；卡自己用同一个编号认领请求
    const bar = read('components/feedback/CapsuleReminderBar.vue')
    assert.match(bar, /settingsUi\.enter\('relay', 'waiting'\)/)
    assert.match(bar, /settingsUi\.requestFocus\('capsule-reminder'\)/)
    assert.ok(!bar.includes("enter('relay', 'appearance')"), '黄条不该再指向「外观与通知」')
    assert.match(read('components/settings/CapsuleReminderSettings.vue'), /settingsUi\.focusSection !== 'capsule-reminder'/)

    // 组的外壳：认 focus-key，直达请求到来时折叠着就展开（并记住，和手动展开一样）
    const shell = read('components/settings/ModeSection.vue')
    assert.match(shell, /focusKey\?: string/)
    assert.match(shell, /settingsUi\.focusSection !== props\.focusKey/)
    assert.match(shell, /groupState\[groupKey\(props\.scope, props\.mode\)\] = true\s+saveGroupState\(/)

    // 分类说明（也是设置里的搜索线索）跟着走
    const reg = read('lib/settingsRegistry.ts')
    const line = (id: string) => reg.split('\n').find(l => l.includes(`id: '${id}'`)) ?? ''
    assert.ok(line('waiting').includes('恢复胶囊提醒'), '等待策略的说明应写到恢复胶囊提醒')
    assert.ok(!line('appearance').includes('恢复胶囊提醒'), '外观与通知的说明不该再写恢复胶囊提醒')
  })

  it('「提示词流转」：共用（用户记忆 / 服务指引 / 规范库）→ 异步对话（只读预览）→ 同步 1:1（流转图 + 两段提示词）', () => {
    const src = read('components/settings/FlowPromptsTab.vue')
    assert.deepEqual(groups(src), ['prompts.shared', 'prompts.async', 'prompts.sync'])
    assert.equal((src.match(/<ModeSection\b/g) ?? []).length, (src.match(/<\/ModeSection>/g) ?? []).length)
    const shared = part(src, 'prompts.shared', 'prompts.async')
    for (const must of ['User Context', '<ServerInstructionsCard />', '规范库 (Skills)']) assert.ok(shared.includes(must), `共用组应含 ${must}`)
    assert.ok(part(src, 'prompts.async', 'prompts.sync').includes('<AsyncContractPreview />'))
    const syncPart = part(src, 'prompts.sync')
    assert.ok(syncPart.includes('<OnlineFlowDiagram />') && syncPart.includes('<FlowPromptsSettings />'))
  })

  it('「快捷标签预设」：快捷回复（输入区预设 + 全局通用）在前，同步 1:1 的阶段模板折叠在后，版本留存在组外', () => {
    const src = read('components/settings/PresetSettings.vue')
    assert.deepEqual(groups(src), ['presets.quick', 'presets.sync'])
    assert.equal((src.match(/<ModeSection\b/g) ?? []).length, (src.match(/<\/ModeSection>/g) ?? []).length)
    const quick = part(src, 'presets.quick', 'presets.sync')
    assert.ok(quick.includes('快捷回复预设（输入区上方的标签）') && quick.includes('全局通用快捷回复预设'))
    assert.ok(!quick.includes('工作流阶段滑块模板'))
    const syncPart = src.slice(tagIndex(src, 'presets.sync'), src.indexOf('<PresetVersionArchive />'))
    assert.ok(syncPart.includes('工作流阶段滑块模板'))
    assert.ok(!syncPart.includes('全局通用快捷回复预设'))
    assert.ok(src.includes('<PresetVersionArchive />') && src.indexOf('<PresetVersionArchive />') > src.lastIndexOf('</ModeSection>'), '版本留存不放进折叠组')
    // e2e（preset-versions）靠这个标题所在行找通用预设的「恢复默认」：行结构不能变
    assert.match(src, /<div class="flex items-center justify-between pb-1\.5 border-b border-border\/70">\s*<div class="flex items-center gap-1\.5">\s*<Sparkles[^>]*\/>\s*<span class="text-xs font-bold font-mono text-foreground">全局通用快捷回复预设<\/span>/)
  })

  it('拆分后的卡：服务指引在自己的卡里（有自己的恢复默认），同步提示词卡只管那两段、不再碰服务指引', () => {
    const card = read('components/settings/ServerInstructionsCard.vue')
    assert.match(card, /settingsStore\.resetServerInstructions\(\)/)
    const sync = read('components/FlowPromptsSettings.vue')
    assert.ok(!/serverInstructions|DEFAULT_SERVER_INSTRUCTIONS|resetServerInstructions/.test(sync), '同步提示词卡不该再碰服务指引')
    assert.match(sync, /handleResetSyncPrompts/)
    assert.ok(!/DEFAULT_SERVER_INSTRUCTIONS/.test(read('components/settings/FlowPromptsTab.vue')))
  })

  // 抓到过的缺陷（#374 的 e2e）：这两张卡原来只调 triggerSaveStatus——它只翻「已自动保存」的指示，并不保存，
  // 改了文字、没动别的设置就刷新会丢。现在：输入只改内存，提交（失焦 @change）走 updateSettings，恢复默认走会保存的 store 方法。
  it('服务指引卡与同步提示词卡：输入改内存、提交时真的保存，页面上「已自动保存」不再是空话', () => {
    const card = read('components/settings/ServerInstructionsCard.vue')
    const script = between(card, '<script setup', '</script>')
    assert.match(script, /function handleInput\(value: string\)[\s\S]*?settingsStore\.settings\.serverInstructions = value/)
    assert.match(script, /function handleCommit\(value: string\)[\s\S]*?settingsStore\.updateSettings\(\{ serverInstructions: value \}\)/)
    assert.match(card, /@input="e => handleInput\(/)
    assert.match(card, /@change="e => handleCommit\(/)
    const sync = read('components/FlowPromptsSettings.vue')
    const syncScript = between(sync, '<script setup', '</script>')
    assert.match(syncScript, /function commitPrompts\(\)[\s\S]*?settingsStore\.updateSettings\(\{ flowPrompts: settingsStore\.settings\.flowPrompts \}\)/)
    assert.match(syncScript, /function insertVariable[\s\S]*?commitPrompts\(\)/, '点「+ {wait_minutes}」插入变量也要保存')
    assert.match(syncScript, /function handleResetSyncPrompts\(\)[\s\S]*?settingsStore\.resetFlowPrompts\('online'\)/)
    assert.equal((sync.match(/@change="commitPrompts"/g) ?? []).length, 2, '两个提示词文本框都在提交时保存')
    // triggerSaveStatus 只翻指示、不保存：这两张卡不该再单独依赖它
    for (const [name, src] of [['ServerInstructionsCard.vue', card], ['FlowPromptsSettings.vue', sync]] as const) {
      const code = between(src, '<script setup', '</script>').replace(/\/\/.*$/gm, '')
      assert.ok(!/triggerSaveStatus/.test(code), `${name} 的脚本里不该再单独调 triggerSaveStatus（它不保存）`)
    }
  })

  it('1:1 年代的「在线」叫法不再出现在这几张卡的可见文字里', () => {
    for (const f of ['components/FlowPromptsSettings.vue', 'components/OnlineFlowDiagram.vue', 'components/settings/ModeSection.vue', 'components/settings/AsyncContractPreview.vue', 'components/settings/ServerInstructionsCard.vue', 'components/settings/WaitingSettings.vue', 'components/settings/PresetSettings.vue', 'components/settings/FlowPromptsTab.vue']) {
      // 去掉脚本与注释，只看模板里的可见文字
      const tpl = between(read(f), '<template>').replace(/<!--[\s\S]*?-->/g, '')
      assert.ok(!tpl.includes('在线'), `${f} 的模板里不该有「在线」`)
    }
  })

  it('分组外壳：按钮带 aria-expanded、内容 v-show 折叠（内容仍在 DOM 里，保存与测试钩子不受影响），展开状态落 localStorage', () => {
    const src = read('components/settings/ModeSection.vue')
    assert.match(src, /:aria-expanded="open"/)
    assert.match(src, /v-show="open"/)
    assert.match(src, /saveGroupState\(/)
    assert.match(src, /loadGroupState\(/)
    assert.match(src, /:data-testid="`mode-group-\$\{scope\}-\$\{mode\}`"/)
    assert.match(src, /:data-open="open \? 'true' : 'false'"/)
  })
})
