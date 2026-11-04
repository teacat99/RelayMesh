// 任务页服务端检索（#279）的 Pinia 仓库：状态机在 lib/workSearchState.ts，这里只把它接上真实的 REST。
import { defineStore } from 'pinia'
import { workItemsApi } from '../api/workItems'
import { createWorkSearchState } from '../lib/workSearchState'

export const useWorkSearchStore = defineStore('workSearch', () => createWorkSearchState((req, signal) => workItemsApi.search(req, signal)))
