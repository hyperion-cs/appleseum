import { computed, onScopeDispose, ref, watch } from 'vue'
import { useTimeoutFn } from '@vueuse/core'
import { apiErrorCode } from '../api/errors.ts'
import { api } from '../api/http.ts'
import type { StoreCatalogPage, StoreListResult, StoreSourceInfo } from '../api/types.ts'
import { useAlive, useLatest } from './lifetime.ts'
import { useAppList, type ListContext } from './useAppList.ts'

const defaultStoreId = 'hyperion-cs/appleseum-store'
const syncPollMs = 1_000

// Storefront backed by GitHub Releases index caches (Appleseum Store and future stores).
export function useStoreCatalog(context: ListContext) {
  const { state, active, error } = context
  const alive = useAlive()
  const latestStores = useLatest()

  const stores = ref<StoreSourceInfo[]>([])
  const defStore = ref(defaultStoreId)
  const storeId = ref(defaultStoreId)

  const selectedStore = computed(
    () => stores.value.find((item) => item.id === storeId.value) ?? null,
  )

  const { start: pollSyncLater, stop: stopSyncPoll } = useTimeoutFn(
    () => void loadStores(),
    syncPollMs,
    { immediate: false },
  )

  const list = useAppList<StoreCatalogPage>('store', context, {
    params(params) {
      if (storeId.value) params.set('store', storeId.value)
    },
    selectQuery() {
      return storeId.value ? new URLSearchParams({ store: storeId.value }).toString() : ''
    },
  })

  async function loadStores(reloadAfterSync = true) {
    stopSyncPoll()
    if (!alive() || !active.value) return
    const current = latestStores.start()
    const targetStoreId = storeId.value
    const wasSyncing = Boolean(selectedStore.value?.syncing)
    const prevReleaseId = selectedStore.value?.releaseId ?? ''
    const prevSyncedAt = selectedStore.value?.syncedAt ?? ''
    try {
      const result = await api.get<StoreListResult>('/store/stores')
      if (!current() || !alive()) return
      stores.value = result.stores
      defStore.value = result.defStore || defaultStoreId
      if (!result.stores.some((item) => item.id === storeId.value)) {
        storeId.value = result.stores[0]?.id ?? defStore.value
      }
      const nextStore = selectedStore.value
      if (active.value && nextStore?.syncing) {
        pollSyncLater()
      } else if (
        reloadAfterSync &&
        wasSyncing &&
        nextStore &&
        !nextStore.syncing &&
        (nextStore.releaseId !== prevReleaseId ||
          nextStore.syncedAt !== prevSyncedAt ||
          !list.rows.value.length)
      ) {
        list.clearPages()
        void list.load(true)
      }
    } catch (e) {
      if (!current() || !alive()) return
      if (wasSyncing) {
        stores.value = stores.value.map((item) =>
          item.id === targetStoreId ? { ...item, syncing: false } : item,
        )
      }
      if (!error.value) error.value = apiErrorCode(e)
    }
  }

  watch(
    () => list.loading.value,
    (loading, was) => {
      if (was && !loading && (selectedStore.value?.syncing || !stores.value.length)) {
        void loadStores(false)
      }
    },
  )

  watch(active, (on) => {
    if (on) {
      void loadStores()
    } else {
      stopSyncPoll()
      latestStores.cancel()
    }
  })

  onScopeDispose(() => {
    stopSyncPoll()
    latestStores.cancel()
  })

  watch(
    () => state.value.downloadsActive,
    () => {
      list.clearPages()
      if (active.value) void list.load(true)
    },
  )

  watch(storeId, (next, prev) => {
    if (next === prev) return
    list.setSelection([])
    list.cursor.value = ''
    list.clearPages()
    if (active.value) void list.load()
  })

  if (active.value) void loadStores()

  return {
    ...list,
    canSelect: () => true,
    stores,
    defStore,
    storeId,
    selectedStore,
    loadStores,
  }
}
