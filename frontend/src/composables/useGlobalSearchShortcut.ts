import { onBeforeUnmount, onMounted } from 'vue'
import { isSearchShortcut, shortcutOptedOut } from '../lib/searchUi'
import { useAuthStore } from '../stores/auth'
import { useGlobalSearchStore } from '../stores/globalSearch'
import { useAppMode } from './useAppMode'
import { useSearchContext } from './useSearchContext'

/**
 * Ctrl+K（macOS 是 ⌘K）打开全局搜索，再按一次关闭（#266）。
 * 让路的情形：未登录；人在 ExecMesh 里（全文检索只覆盖 RelayMesh 的文档 / 任务 / 会话 / 群聊）；终端里（Ctrl+K 是「删到行尾」）；
 * 元素带 data-global-shortcuts="off"；输入法组词中；已经有别的对话框开着（不在上面再叠一层）。
 */
export function useGlobalSearchShortcut(): void {
  const searchContext = useSearchContext()
  const auth = useAuthStore()
  const store = useGlobalSearchStore()
  const appMode = useAppMode()

  function onKeydown(ev: KeyboardEvent) {
    if (!isSearchShortcut(ev)) return
    if (!auth.isAuthenticated || appMode.value !== 'relay') return
    if (shortcutOptedOut(ev.target as Element | null)) return
    // 搜索框自己开着时按它是关闭；别的对话框开着时让它保持原样，不在上面再叠一层
    if (!store.isOpen && document.querySelector('[role="dialog"][data-state="open"], [role="alertdialog"][data-state="open"]')) return
    ev.preventDefault()
    store.toggle(searchContext())
  }

  onMounted(() => window.addEventListener('keydown', onKeydown))
  onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
}
