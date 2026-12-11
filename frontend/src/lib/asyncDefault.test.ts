// 运行：pnpm --dir frontend run test:unit
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import {
  ASYNC_DEFAULT_KEY,
  ASYNC_DEFAULT_TITLE,
  asyncDefaultExplain,
  asyncDefaultOn,
} from './asyncDefault'

describe('asyncDefaultOn：只有明确存了 false 才是关', () => {
  it('没存过（缺失 / undefined / null）按开——新默认，缺失不等于 false', () => {
    assert.equal(asyncDefaultOn({}), true)
    assert.equal(asyncDefaultOn({ asyncDefaultNonBlocking: undefined }), true)
    assert.equal(asyncDefaultOn({ asyncDefaultNonBlocking: null }), true)
    assert.equal(asyncDefaultOn(undefined), true)
    assert.equal(asyncDefaultOn(null), true)
  })
  it('存了布尔就照着读', () => {
    assert.equal(asyncDefaultOn({ asyncDefaultNonBlocking: true }), true)
    assert.equal(asyncDefaultOn({ asyncDefaultNonBlocking: false }), false)
  })
  it('不是布尔的脏值（旧数据、手改）不会把开关当成关', () => {
    // 服务端会拒绝非布尔的保存；这里只保证读取侧保守：认不出的值按默认开。
    assert.equal(asyncDefaultOn({ asyncDefaultNonBlocking: 0 as unknown as boolean }), true)
    assert.equal(asyncDefaultOn({ asyncDefaultNonBlocking: 'false' as unknown as boolean }), true)
  })
  it('键名与 Go 端 store.GlobalAppSettings 的 JSON 标签一致', () => {
    assert.equal(ASYNC_DEFAULT_KEY, 'asyncDefaultNonBlocking')
  })
})

describe('说明文案', () => {
  it('开着：说清楚默认、不影响什么、批准怎么走', () => {
    const t = asyncDefaultExplain(true)
    for (const must of ['interactive_feedback', '没写 wait', '不阻塞的通知', 'wait:true', '确认卡', '同步对话']) {
      assert.ok(t.includes(must), `开着时的说明应写明 ${must}`)
    }
  })
  it('关着：说清楚回到了以前的样子、显式 wait:false 仍可用', () => {
    const t = asyncDefaultExplain(false)
    for (const must of ['已关闭', '一律阻塞', 'wait:false']) {
      assert.ok(t.includes(must), `关着时的说明应写明 ${must}`)
    }
  })
  it('标题点明场景', () => {
    assert.ok(ASYNC_DEFAULT_TITLE.includes('异步对话') && ASYNC_DEFAULT_TITLE.includes('不阻塞'))
  })
})

// 接线：组件读写同一个键、挂在「等待与超时」设置页里；「全部恢复默认」会把开关一并复位；
// 默认值里不预置这个键（预置会让每次保存都把 true 钉死、盖掉别的设备关掉的开关）。
describe('接线（源码）', () => {
  function srcDir(): string {
    for (const base of [join(process.cwd(), 'src'), join(process.cwd(), 'frontend', 'src')]) {
      if (existsSync(join(base, 'lib', 'asyncDefault.test.ts'))) return base
    }
    throw new Error('找不到 frontend/src，请在仓库根目录或 frontend 目录下运行测试')
  }
  const read = (rel: string) => readFileSync(join(srcDir(), rel), 'utf8')

  it('AsyncDefaultPref 用共享的键与判定，保存只写这一个键', () => {
    const src = read('components/settings/AsyncDefaultPref.vue')
    assert.match(src, /asyncDefaultOn\(settingsStore\.settings\)/)
    assert.match(src, /updateSettings\(\{ \[ASYNC_DEFAULT_KEY\]: next \}\)/)
    assert.match(src, /data-testid="async-default-switch"/)
  })
  it('WaitingSettings 挂载了这一项', () => {
    const src = read('components/settings/WaitingSettings.vue')
    assert.match(src, /import AsyncDefaultPref from '\.\/AsyncDefaultPref\.vue'/)
    assert.match(src, /<AsyncDefaultPref \/>/)
  })
  it('设置类型声明了这个键；默认值里没有它；全部恢复默认会把它复位成 true', () => {
    const src = read('stores/settings.ts')
    assert.match(src, /asyncDefaultNonBlocking\?: boolean/)
    const defaults = src.slice(src.indexOf('const DEFAULT_SETTINGS'), src.indexOf('type StatusKey'))
    assert.ok(defaults.length > 100 && !defaults.includes('asyncDefaultNonBlocking'), '默认值里不该预置这个键')
    const reset = src.slice(src.indexOf('function resetToDefault()'), src.indexOf('// 读取按「发出的先后」落地'))
    assert.match(reset, /asyncDefaultNonBlocking: true/)
  })
})
