import { createApp } from 'vue'
import { createPinia } from 'pinia'
import App from './App.vue'
import router from './router'
import { useThemeStore } from './stores/theme'
import { useSettingsStore } from './stores/settings'
import { installPerfProbe } from './utils/perf'
import { installChunkFailureHandling } from './utils/chunkFailure'
import { pruneBrowserDrafts } from './lib/localDraft'
import { dropLegacyStorageKeys } from './lib/legacyKeys'
import { diag } from './lib/pageDiag'
import { installCacheStats, type CacheStatsHandle } from './lib/cacheStats'
import { installBundleStats, type BundleStatsHandle } from './api/openBundle'
import { applyViewportMode } from './lib/viewportMode'
import './assets/globals.css'

// 已经删掉的功能留在本机存储里的开关键（旧聊天视图、预览视图的「经典」开关）：启动时清一次，选过经典的设备从此直接看预览视图（#166）
dropLegacyStorageKeys()

// 灰度开关 ?rm_diag=vv（诊断模式 #290 的设施，#296 / P2；默认关，生产行为不变）：软键盘弹起时只缩可视视口、不缩布局视口
// （viewport meta 追加 interactive-widget=resizes-visual，见 lib/viewportMode.ts）。越早越好：趁应用还没挂载、没有第一帧时就改。
if (diag.on('vv')) applyViewportMode(document, 'resizes-visual')

const app = createApp(App)
const pinia = createPinia()

app.use(pinia)
app.use(router)

// 页面开着期间热更新会换掉分块文件名：懒加载的页面 / 窗口加载失败时给出「刷新」提示，而不是点了没反应（#137）。
installChunkFailureHandling(router)

// 仅开发模式：挂载 window.__rmPerf 度量探针（D-171 / P0），生产构建整段树摇移除
if (import.meta.env.DEV) {
  installPerfProbe({ getStore: (name: string) => (pinia as any)._s.get(name) })
}

// 缓存命中 / 未命中原因 / 作废原因计数（#365 零期，lib/cacheStats.ts）：生产构建也挂，只有 snapshot() 与 reset() 两个函数，
// 计数里只有次数与固定的类别词，不含工作流名与任务内容；只读验收脚本与控制台用 window.__rmCacheStats.snapshot() 取。
installCacheStats(window as unknown as { __rmCacheStats?: CacheStatsHandle })
// 合并请求的计数（#365 三期 S9）：只有次数；只读验收脚本用 window.__rmBundleStats.snapshot() 核对「请求确实被合并了」
installBundleStats(window as unknown as { __rmBundleStats?: BundleStatsHandle })

// 显式初始化主题状态，确保 DOM 类名、状态与图标绝对一致
const themeStore = useThemeStore()
themeStore.init()

// 显式从后端拉取并同步全局系统设置
const settingsStore = useSettingsStore()
settingsStore.fetchRemoteSettings()

app.mount('#app')

// 本机草稿（#144）：启动时清一次过期 / 损坏的，并把总量压在上限内；放到空闲时做，不挡首屏
setTimeout(() => {
  try {
    pruneBrowserDrafts()
  } catch {
    /* 清理失败不影响使用 */
  }
}, 2000)
