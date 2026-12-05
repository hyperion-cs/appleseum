<script setup lang="ts">
import { computed, defineAsyncComponent, reactive, ref, toRef } from 'vue'
import { useRouter } from 'vue-router'
import { api } from '../api/http.ts'
import type {
  State,
  StoreCatalogItem,
  StoreDownloadRequest,
  StoreDownloadVersion,
  StoreRefreshRequest,
} from '../api/types.ts'
import { useAlive } from '../composables/lifetime.ts'
import { useReadError } from '../composables/useAction.ts'
import { useListScreen } from '../composables/useListScreen.ts'
import { useStoreCatalog } from '../composables/useStoreCatalog.ts'
import { errorText, t, useErrorMessage } from '../i18n/index.ts'
import ChoiceSelect from '../components/ChoiceSelect.vue'
import Icon from '../components/Icon.vue'
import ListMenu from '../components/ListMenu.vue'
import MenuButton from '../components/MenuButton.vue'
import MessageDialog from '../components/MessageDialog.vue'
import Modal, { waitModalClose } from '../components/Modal.vue'
import StoreCatalogRow from '../components/StoreCatalogRow.vue'
import AppTable from './AppTable.vue'
import { appColumns } from './columns.ts'
import { loadStoreAppDetailsDialog, loadStoreDownloadDialog, warm } from './lazy.ts'

const StoreAppDetailsDialog = defineAsyncComponent(loadStoreAppDetailsDialog)
const StoreDownloadDialog = defineAsyncComponent(loadStoreDownloadDialog)
const props = defineProps<{ state: State; active: boolean; systemNotice?: boolean }>()
const emit = defineEmits<{ downloads: [] }>()

const router = useRouter()
const alive = useAlive()
const { code: errorCode, message: error } = useErrorMessage()

const list = reactive(
  useStoreCatalog({
    state: toRef(props, 'state'),
    error: useReadError(errorCode),
    active: toRef(props, 'active'),
  }),
)

const {
  notice,
  running: busyTask,
  busy,
  run,
  dialog,
  openDialog,
  closeDialog,
  toggle,
  selectAll,
  clearSelection,
  toggleAll,
  chosen,
} = useListScreen<StoreCatalogItem, 'source'>(list, errorCode, () => {})

const columns = computed(() => appColumns(['name', 'version', 'size', 'releasedAt'], list.canSort))
const dialogTitle = computed(() =>
  dialog.value === 'source' ? t.value.storeSourceMenu : t.value.more,
)

const storeOptions = computed(() =>
  list.stores.length
    ? list.stores.map((item) => ({
        value: item.id,
        label: item.name || item.id,
        detail: item.id,
      }))
    : [{ value: list.storeId, label: list.storeId }],
)

const refreshPending = ref(false)
const refreshing = computed(() => refreshPending.value || Boolean(list.selectedStore?.syncing))
const refreshLabel = computed(() => (refreshing.value ? t.value.refreshingLabel : t.value.refresh))

async function refresh() {
  if (refreshing.value || busy.value) return
  refreshPending.value = true
  await run(async () => {
    await api.post('/store/refresh', {
      storeId: list.storeId,
    } satisfies StoreRefreshRequest)
    await list.loadStores(false)
    if (!alive()) return
    list.clearPages()
    await list.load(true)
  }, 'refresh')
  refreshPending.value = false
}

const downloading = ref<{
  storeId: string
  ids: string[]
  names: Record<string, string>
  icons: Record<string, string>
} | null>(null)

function download() {
  if (!chosen()) return
  const ids = [...list.marked]
  downloading.value = {
    storeId: list.storeId,
    ids,
    names: Object.fromEntries(list.rows.map((row) => [row.id, row.name])),
    icons: Object.fromEntries(list.rows.map((row) => [row.id, row.icon])),
  }
}

function downloadRow(row: StoreCatalogItem) {
  if (busy.value) return
  list.setSelection([row.id])
  download()
}

function startDownloads(versions: StoreDownloadVersion[]) {
  const current = downloading.value
  if (!current) return
  return run(async () => {
    await api.post('/store/downloads', {
      storeId: current.storeId,
      selection: { ids: current.ids, filter: null },
      versions,
    } satisfies StoreDownloadRequest)
    if (!alive()) return
    const closed = waitModalClose()
    downloading.value = null
    list.setSelection([])
    list.clearPages()
    emit('downloads')
    await closed
    if (alive()) await router.push({ name: 'library' })
  }, 'download')
}

const detailsTarget = ref<{
  storeId: string
  bundleId: string
  name?: string
  icon?: string
} | null>(null)
const canViewDetails = computed(() => list.marked.size === 1)

function openDetails() {
  if (!canViewDetails.value) return
  const [bundleId] = list.marked
  if (!bundleId) return
  const row = list.rows.find((item) => item.id === bundleId)
  closeDialog()
  detailsTarget.value = {
    storeId: list.storeId,
    bundleId,
    name: row?.name,
    icon: row?.icon,
  }
}
</script>

<template>
  <div>
    <AppTable
      v-model:query="list.query"
      class="store-catalog-table"
      :list="list"
      :columns="columns"
      :label="t.sourceAppleseumStore"
      :busy="busy"
      :waiting="refreshing && !list.rows.length"
      @toggle-all="toggleAll"
      @menu="openDialog('menu')"
    >
      <template #actions>
        <button
          class="primary"
          :class="{ pending: busyTask === 'download' }"
          :disabled="busy || !list.marked.size"
          :aria-busy="busyTask === 'download'"
          :aria-label="t.download"
          :title="t.download"
          @click="download"
          @pointerenter="list.marked.size && warm(loadStoreDownloadDialog)"
          @focus="list.marked.size && warm(loadStoreDownloadDialog)"
        >
          <Icon name="download" :size="18" />
          <span>{{ t.download }}</span>
          <span v-if="list.marked.size">{{ t.countInParens(list.marked.size) }}</span>
        </button>
        <button
          class="refresh-button"
          :class="{ pending: refreshing }"
          :disabled="refreshing || busy"
          :aria-busy="refreshing"
          :aria-label="refreshLabel"
          :title="refreshLabel"
          @click="refresh"
        >
          <Icon name="refresh" :size="18" />
          <span>{{ refreshLabel }}</span>
        </button>
      </template>
      <template #before>
        <p v-if="list.backgroundError && !systemNotice && !errorCode" class="notice" role="alert">
          {{ errorText(list.backgroundError) }}
        </p>
      </template>
      <template #empty>
        <strong>{{ list.query ? t.emptySearch : t.empty }}</strong>
        <p>{{ list.query ? t.emptySearch : t.storeEmpty }}</p>
        <button v-if="!list.query && !refreshing" class="primary" :disabled="busy" @click="refresh">
          <Icon name="refresh" :size="18" />
          {{ t.refresh }}
        </button>
      </template>
      <StoreCatalogRow
        v-for="row in list.rows"
        :key="row.id"
        :row="row"
        :marked="list.marked.has(row.id)"
        :busy="busy"
        @toggle="toggle(row)"
        @activate="downloadRow(row)"
      />
    </AppTable>
    <MessageDialog
      v-if="!dialog && !downloading && !detailsTarget && (errorCode || notice)"
      :code="errorCode"
      :message="notice"
      @close="errorCode = notice = ''"
    />
    <Modal v-if="dialog" :dismissible="!busy" :title="dialogTitle" @close="closeDialog">
      <div v-if="dialog === 'source'" class="store-source-dialog">
        <ChoiceSelect
          v-model="list.storeId"
          :label="t.storeSourceLabel"
          :options="storeOptions"
          :disabled="busy || refreshing || storeOptions.length <= 1"
        />
        <p class="store-source-hint">{{ t.storeSourceHint }}</p>
        <div class="modal-actions">
          <button @click="closeDialog">{{ t.close }}</button>
        </div>
      </div>
      <ListMenu
        v-else
        :columns="columns"
        :sort="list.sort"
        :direction="list.direction"
        :error="error"
        :busy="busy"
        :searching="!!list.query"
        :rows="list.rows.length"
        :selected="list.marked.size"
        @sort="list.changeSort"
        @select-all="selectAll"
        @clear="clearSelection"
      >
        <MenuButton
          icon="eye"
          :disabled="busy || !canViewDetails"
          @click="openDetails"
          @pointerenter="canViewDetails && warm(loadStoreAppDetailsDialog)"
          @focus="canViewDetails && warm(loadStoreAppDetailsDialog)"
        >
          {{ t.details }}
        </MenuButton>
        <MenuButton icon="library" :disabled="busy" @click="openDialog('source')">
          {{ t.storeSourceMenu }}
        </MenuButton>
      </ListMenu>
    </Modal>
    <StoreAppDetailsDialog
      v-if="detailsTarget"
      :key="detailsTarget.storeId + ':' + detailsTarget.bundleId"
      :store-id="detailsTarget.storeId"
      :bundle-id="detailsTarget.bundleId"
      :name="detailsTarget.name"
      :icon="detailsTarget.icon"
      @close="detailsTarget = null"
    />
    <StoreDownloadDialog
      v-if="downloading"
      :store-id="downloading.storeId"
      :ids="downloading.ids"
      :names="downloading.names"
      :icons="downloading.icons"
      :busy="busy"
      :error="error"
      @close="((downloading = null), (errorCode = ''))"
      @confirm="startDownloads"
    />
  </div>
</template>

<style>
.store-source-dialog {
  display: grid;
  gap: var(--s4);
}
.store-source-hint {
  margin: 0;
  font-size: var(--sm);
}
.store-catalog-table th:nth-child(3) {
  width: 22%;
}
.store-catalog-table th:nth-child(4) {
  width: 14%;
}
</style>
