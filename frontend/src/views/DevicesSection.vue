<script setup lang="ts">
import { useTimeoutFn } from '@vueuse/core'
import { computed, onMounted, ref, watch } from 'vue'
import { apiErrorCode } from '../api/errors.ts'
import { api } from '../api/http.ts'
import { nextSortDirection } from '../api/pagination.ts'
import { matchesSearch, prepareSearchQuery } from '../api/searchNorm.ts'
import type {
  DeviceExport,
  DeviceList,
  DeviceModel,
  DeviceSummary,
  MacOsVersion,
  State,
} from '../api/types.ts'
import { useAlive, useLatest } from '../composables/lifetime.ts'
import { useAction } from '../composables/useAction.ts'
import { useClientPagination } from '../composables/useClientPagination.ts'
import { usePageSizing } from '../composables/usePageSizing.ts'
import { date } from '../i18n/format.ts'
import { t, useErrorMessage } from '../i18n/index.ts'
import { copyText, downloadFile } from '../platform/browser.ts'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import DataTable from '../components/DataTable.vue'
import Icon from '../components/Icon.vue'
import ListMenu from '../components/ListMenu.vue'
import MenuButton from '../components/MenuButton.vue'
import Modal, { waitModalClose } from '../components/Modal.vue'
import TableRow from '../components/TableRow.vue'
import TableToolbar from '../components/TableToolbar.vue'
import type { TableColumn } from '../components/table.ts'
import DeviceAddDialog from './DeviceAddDialog.vue'
import DeviceDetailsDialog from './DeviceDetailsDialog.vue'

const copyConfirmMs = 2_000

const props = defineProps<{ state: State }>()
const emit = defineEmits<{ changed: []; reauth: [] }>()
const alive = useAlive()
const latest = useLatest()
const items = ref<DeviceSummary[]>([])
const models = ref<DeviceModel[]>([])
const osVersions = ref<MacOsVersion[]>([])
const loading = ref(false)
const query = ref('')
const sort = ref('updatedAt')
const direction = ref<'asc' | 'desc'>('desc')
const selected = ref(new Set<string>())
const menu = ref(false)
const dialog = ref<'add' | 'details' | 'export' | 'activate' | 'delete' | null>(null)
const detailTarget = ref<DeviceSummary | null>(null)
const activateTarget = ref<DeviceSummary | null>(null)
const deleteTargets = ref<DeviceSummary[]>([])
const exported = ref<DeviceExport | null>(null)
const { limit, choosePageSize } = usePageSizing(() => 'devices')
const { code: errorCode, message: error } = useErrorMessage()
const { busy, run } = useAction(errorCode)
const {
  isPending: copied,
  start: showCopied,
  stop: hideCopied,
} = useTimeoutFn(() => {}, copyConfirmMs, { immediate: false })

const columns = computed<TableColumn[]>(() => [
  { key: 'machineName', label: t.value.deviceName, class: 'device-name' },
  { key: 'guid', label: 'GUID', class: 'device-guid' },
  { key: 'modelName', label: t.value.deviceModel, class: 'device-model' },
  { key: 'updatedAt', label: t.value.devicesUpdatedAt, class: 'device-updated' },
])

const hasQuery = computed(() => Boolean(prepareSearchQuery(query.value).norm))

const filtered = computed(() => {
  const q = prepareSearchQuery(query.value)
  if (!q.norm) return items.value
  return items.value.filter((item) =>
    matchesSearch(
      [
        item.machineName,
        item.guid,
        item.serialNumber,
        item.modelName,
        item.settings.model,
        item.deviceId,
      ],
      q,
    ),
  )
})

function compareDevices(a: DeviceSummary, b: DeviceSummary): number {
  if (a.current !== b.current) return a.current ? -1 : 1
  const dir = direction.value === 'asc' ? 1 : -1
  let cmp = 0
  switch (sort.value) {
    case 'machineName':
      cmp = a.machineName.localeCompare(b.machineName)
      break
    case 'guid':
      cmp = a.guid.localeCompare(b.guid)
      break
    case 'modelName':
      cmp = a.modelName.localeCompare(b.modelName)
      break
    default:
      cmp = a.updatedAt.localeCompare(b.updatedAt)
      break
  }
  return (cmp || a.id.localeCompare(b.id)) * dir
}

const sorted = computed(() => [...filtered.value].sort(compareDevices))
const pager = useClientPagination(() => sorted.value, {
  pageSize: limit,
  choosePageSize,
})

const allFilteredSelected = computed(
  () =>
    filtered.value.length > 0 &&
    selected.value.size === filtered.value.length &&
    filtered.value.every((item) => selected.value.has(item.id)),
)
const someFilteredSelected = computed(() => selected.value.size > 0 && !allFilteredSelected.value)
const selectedItems = computed(() => items.value.filter((item) => selected.value.has(item.id)))
const selectedHasCurrent = computed(() => selectedItems.value.some((item) => item.current))
const canDeleteCurrent = computed(() => !props.state.account)
const deleteDisabled = computed(
  () => busy.value || !selected.value.size || (selectedHasCurrent.value && !canDeleteCurrent.value),
)

const switchLocked = computed(
  () =>
    props.state.auth.busy ||
    (Boolean(props.state.account) && props.state.auth.state === 'code') ||
    props.state.downloadsActive,
)
const canActivateSelected = computed(
  () =>
    !busy.value &&
    !switchLocked.value &&
    selectedItems.value.length === 1 &&
    !selectedItems.value[0]!.current,
)

watch(query, () => {
  pager.pageIndex.value = 0
})

watch(items, (list) => {
  const valid = new Set(list.map((item) => item.id))
  const next = new Set([...selected.value].filter((id) => valid.has(id)))
  if (next.size !== selected.value.size) selected.value = next
})

function changeSort(key: string) {
  errorCode.value = ''
  direction.value = nextSortDirection(sort.value, direction.value, key)
  sort.value = key
  pager.pageIndex.value = 0
}

function toggle(id: string) {
  if (busy.value) return
  const next = new Set(selected.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  selected.value = next
}

function selectAll() {
  selected.value = new Set(filtered.value.map((item) => item.id))
  menu.value = false
}

function clearSelection() {
  selected.value = new Set()
  menu.value = false
}

function toggleAll() {
  if (busy.value) return
  if (selected.value.size > 0) clearSelection()
  else selectAll()
}

async function load() {
  const current = latest.start()
  loading.value = true
  try {
    const res = await api.get<DeviceList>('/admin/devices')
    if (!current()) return
    items.value = res.items
    models.value = res.models
    osVersions.value = res.osVersions
    if (detailTarget.value) {
      detailTarget.value = res.items.find((item) => item.id === detailTarget.value!.id) ?? null
      if (!detailTarget.value && dialog.value === 'details') dialog.value = null
    }
  } catch (e) {
    if (current()) errorCode.value = apiErrorCode(e)
  } finally {
    if (current()) loading.value = false
  }
}

function openAdd() {
  errorCode.value = ''
  menu.value = false
  dialog.value = 'add'
}

function onCreated(created: DeviceSummary) {
  dialog.value = null
  void load()
  if (created.current) emit('changed')
}

function onImported(imported: DeviceSummary[]) {
  dialog.value = null
  void load()
  if (imported.some((item) => item.current)) emit('changed')
}

function openDetails(item: DeviceSummary) {
  if (busy.value) return
  errorCode.value = ''
  menu.value = false
  detailTarget.value = item
  dialog.value = 'details'
}

function openDetailsSelected() {
  if (selectedItems.value.length !== 1) return
  openDetails(selectedItems.value[0]!)
}

function onUpdated(updated: DeviceSummary) {
  dialog.value = null
  detailTarget.value = null
  void load()
  if (updated.current) emit('changed')
}

function onRenamed(updated: DeviceSummary) {
  detailTarget.value = updated
  void load()
  if (updated.current) emit('changed')
}

async function onReauth() {
  const closed = waitModalClose()
  dialog.value = null
  detailTarget.value = null
  await closed
  if (alive()) emit('reauth')
}

function requestActivateSelected() {
  if (!canActivateSelected.value) return
  const target = selectedItems.value[0]!
  menu.value = false
  errorCode.value = ''
  if (props.state.account) {
    activateTarget.value = target
    dialog.value = 'activate'
    return
  }
  void runActivate(target)
}

function runActivate(target: DeviceSummary) {
  return run(async () => {
    await api.post<DeviceSummary>('/admin/devices/' + target.id + '/activate')
    if (!alive()) return
    selected.value = new Set()
    dialog.value = null
    activateTarget.value = null
    await load()
    if (alive()) emit('changed')
  })
}

function exportSelected() {
  if (busy.value || !selected.value.size) return
  menu.value = false
  exported.value = null
  hideCopied()
  errorCode.value = ''
  dialog.value = 'export'
  const ids = selectedItems.value.map((item) => item.id)
  void run(async () => {
    const result = await api.post<DeviceExport>('/admin/devices/export', { ids })
    if (!alive()) return
    exported.value = result
  })
}

async function copyToken() {
  if (!exported.value?.token) return
  try {
    await copyText(exported.value.token)
    errorCode.value = ''
    showCopied()
  } catch {
    errorCode.value = 'copy_failed'
  }
}

function downloadJson() {
  if (!exported.value) return
  downloadFile(
    new Blob([exported.value.json], { type: 'application/json' }),
    exported.value.filename,
  )
}

function askDeleteSelected() {
  if (!selectedItems.value.length || (selectedHasCurrent.value && !canDeleteCurrent.value)) return
  menu.value = false
  deleteTargets.value = [...selectedItems.value]
  errorCode.value = ''
  dialog.value = 'delete'
}

function confirmDelete() {
  if (!deleteTargets.value.length) return
  const ids = deleteTargets.value.map((item) => item.id)
  return run(async () => {
    await api.post('/admin/devices/delete', { ids })
    if (!alive()) return
    selected.value = new Set()
    dialog.value = null
    deleteTargets.value = []
    await load()
  })
}

function closeDialog() {
  if (busy.value) return
  dialog.value = null
  menu.value = false
  detailTarget.value = null
  activateTarget.value = null
  exported.value = null
  hideCopied()
  deleteTargets.value = []
  errorCode.value = ''
}

watch(
  () => props.state.account?.id,
  () => {
    void load()
  },
)

onMounted(() => {
  void load()
})
</script>

<template>
  <section class="panel devices-panel" :aria-label="t.deviceTitle">
    <div class="devices-heading">
      <h2 class="devices-title">
        <Icon name="laptop" :size="22" />
        <span>{{ t.deviceTitle }}</span>
      </h2>
      <p class="muted">{{ t.deviceDescription }}</p>
    </div>

    <p v-if="errorCode && !dialog" class="notice" role="alert">{{ error }}</p>

    <DataTable
      class="devices-table"
      :columns="columns"
      :sort="sort"
      :direction="direction"
      :selection="{
        checked: allFilteredSelected,
        partial: someFilteredSelected,
        disabled: busy || (!filtered.length && !selected.size),
      }"
      :pagination="pager.pagination(loading || busy)"
      :loading="loading && !items.length"
      :empty="!loading && !filtered.length"
      :empty-text="hasQuery ? t.emptySearch : !state.account ? t.devicesEmptyGuest : t.devicesEmpty"
      @sort="changeSort"
      @toggle-all="toggleAll"
      @page-size="pager.choosePageSize"
      @navigate="pager.navigate"
    >
      <template #toolbar>
        <TableToolbar
          v-model:query="query"
          :search-label="t.devicesSearch"
          menu
          mobile-menu
          @menu="menu = true"
        >
          <button
            type="button"
            class="primary"
            :disabled="busy"
            :aria-label="t.devicesAdd"
            :title="t.devicesAdd"
            @click="openAdd"
          >
            <Icon name="plus" :size="18" />
            <span>{{ t.devicesAdd }}</span>
          </button>
          <button
            type="button"
            class="desktop-only"
            :disabled="busy || selected.size !== 1"
            :aria-label="t.devicesDetails"
            :title="t.devicesDetails"
            @click="openDetailsSelected"
          >
            <Icon name="eye" :size="18" />
            <span>{{ t.devicesDetails }}</span>
          </button>
          <button
            type="button"
            class="desktop-only"
            :disabled="!canActivateSelected"
            :aria-label="t.devicesSetCurrent"
            :title="t.devicesSetCurrent"
            @click="requestActivateSelected"
          >
            <Icon name="check" :size="18" />
            <span>{{ t.devicesSetCurrent }}</span>
          </button>
          <button
            type="button"
            class="desktop-only"
            :disabled="busy || !selected.size"
            :aria-label="t.devicesExport"
            :title="t.devicesExport"
            @click="exportSelected"
          >
            <Icon name="copy" :size="18" />
            <span>{{ t.devicesExport }}</span>
          </button>
          <button
            type="button"
            class="danger"
            :disabled="deleteDisabled"
            :aria-label="t.remove"
            :title="t.remove"
            @click="askDeleteSelected"
          >
            <Icon name="trash" :size="18" />
            <span>{{ t.remove }}</span>
          </button>
        </TableToolbar>
      </template>

      <TableRow
        v-for="item in pager.pagedItems.value"
        :key="item.id"
        selection
        selectable
        activatable
        :selected="selected.has(item.id)"
        :disabled="busy"
        :label="item.machineName"
        @toggle="toggle(item.id)"
        @activate="openDetails(item)"
      >
        <td class="app-cell device-name-cell">
          <div class="device-summary">
            <div class="device-item-title">
              <strong>{{ item.machineName }}</strong>
              <span v-if="item.current" class="device-badge">{{ t.devicesCurrentBadge }}</span>
            </div>
            <span class="mobile-only app-meta mono">GUID: {{ item.guid }}</span>
            <span class="mobile-only app-meta">{{ item.modelName }}</span>
          </div>
        </td>
        <td class="detail-cell mono device-guid">{{ item.guid }}</td>
        <td class="detail-cell device-model">{{ item.modelName }}</td>
        <td class="detail-cell device-updated">{{ date(item.updatedAt) }}</td>
      </TableRow>
    </DataTable>

    <Modal v-if="menu" :title="t.more" @close="closeDialog">
      <ListMenu
        :columns="columns"
        :sort="sort"
        :direction="direction"
        :error="error"
        :busy="busy"
        :searching="hasQuery"
        :rows="filtered.length"
        :selected="selected.size"
        @sort="changeSort"
        @select-all="selectAll"
        @clear="clearSelection"
      >
        <MenuButton
          icon="eye"
          class="mobile-only"
          :disabled="busy || selected.size !== 1"
          @click="openDetailsSelected"
        >
          {{ t.devicesDetails }}
        </MenuButton>
        <MenuButton
          icon="check"
          class="mobile-only"
          :disabled="!canActivateSelected"
          @click="requestActivateSelected"
        >
          {{ t.devicesSetCurrent }}
        </MenuButton>
        <MenuButton
          icon="copy"
          class="mobile-only"
          :disabled="busy || !selected.size"
          @click="exportSelected"
        >
          {{ t.devicesExport }}
        </MenuButton>
      </ListMenu>
    </Modal>

    <DeviceAddDialog
      v-if="dialog === 'add'"
      @created="onCreated"
      @imported="onImported"
      @close="closeDialog"
    />

    <DeviceDetailsDialog
      v-if="dialog === 'details' && detailTarget"
      :device="detailTarget"
      :models="models"
      :os-versions="osVersions"
      :state="state"
      @updated="onUpdated"
      @renamed="onRenamed"
      @reauth="onReauth"
      @close="closeDialog"
    />

    <Modal
      v-if="dialog === 'export'"
      :dismissible="!busy"
      :title="t.devicesExportTitle(exported?.count ?? selected.size)"
      @close="closeDialog"
    >
      <div class="device-modal-export">
        <p class="muted">
          {{
            (exported?.count ?? selected.size) === 1
              ? t.devicesExportHintSingle
              : t.devicesExportHintBatch(exported?.count ?? selected.size)
          }}
        </p>
        <p v-if="busy && !exported" class="muted" role="status">
          <span class="spinner"></span>
          {{ t.settingsLoading }}
        </p>
        <div v-else-if="exported" class="device-export-box">
          <div class="device-modal-actions">
            <button v-if="exported.token" type="button" class="primary" @click="copyToken">
              <Icon :name="copied ? 'check' : 'copy'" :size="16" />
              {{ copied ? t.settingsCopied : t.settingsCopy }}
            </button>
            <button type="button" :class="{ primary: !exported.token }" @click="downloadJson">
              <Icon name="download" :size="16" />
              {{ t.settingsDownloadFile }}
            </button>
          </div>
        </div>
        <div v-if="errorCode" class="device-error" role="alert">
          {{ error }}
        </div>
      </div>
    </Modal>

    <ConfirmDialog
      v-if="dialog === 'activate' && activateTarget"
      :busy="busy"
      :error="errorCode"
      :title="t.devicesSetCurrentTitle"
      :action="t.devicesSetCurrent"
      @close="closeDialog"
      @confirm="runActivate(activateTarget)"
    >
      <p>{{ t.devicesSetCurrentConfirm }}</p>
      <p class="mono device-confirm-target">
        {{ activateTarget.machineName }} ({{ activateTarget.guid }})
      </p>
    </ConfirmDialog>

    <ConfirmDialog
      v-if="dialog === 'delete' && deleteTargets.length"
      :busy="busy"
      :error="errorCode"
      :title="t.devicesDeleteSelectedTitle(deleteTargets.length)"
      :action="t.remove"
      @close="closeDialog"
      @confirm="confirmDelete"
    >
      <p>{{ canDeleteCurrent ? t.devicesDeleteConfirmGuestText : t.devicesDeleteConfirmText }}</p>
      <p v-for="item in deleteTargets" :key="item.id" class="mono device-confirm-target">
        {{ item.machineName }} ({{ item.guid }})
      </p>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.devices-heading {
  margin-bottom: var(--s3);
}
.devices-heading h2 {
  margin: 0;
}
.devices-title {
  display: flex;
  align-items: center;
  gap: var(--s2);
}
.devices-heading p {
  margin: var(--s1) 0 0;
  font-size: var(--sm);
}
.devices-panel :deep(.toolbar) {
  flex-wrap: wrap;
  gap: var(--s2) var(--s3);
}
.devices-panel :deep(.actions) {
  flex-wrap: wrap;
  min-width: 0;
}
.devices-panel :deep(.search-tools) {
  flex: 1 1 180px;
  justify-content: flex-end;
  min-width: 0;
}
.devices-panel :deep(.search) {
  flex: 1 1 180px;
  width: auto;
  max-width: 260px;
}
.devices-panel :deep(th.device-guid) {
  width: 20%;
}
.devices-panel :deep(th.device-model) {
  width: 28%;
}
.devices-panel :deep(th.device-updated) {
  width: 16%;
}
.device-summary {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.device-item-title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--s2);
  overflow-wrap: anywhere;
}
.device-modal-export {
  display: flex;
  flex-direction: column;
  gap: var(--s3);
}
.device-modal-export p {
  margin: 0;
}
.device-modal-actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s2);
}
.device-modal-actions > button {
  flex: 1 1 auto;
}
.device-error {
  color: var(--danger);
  font-size: var(--sm);
}
.mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  overflow-wrap: anywhere;
}
.device-confirm-target {
  text-align: center;
}
@media (max-width: 820px) {
  .devices-panel :deep(.search-tools) {
    flex: none;
  }
  .devices-panel :deep(.search) {
    max-width: none;
  }
}
@media (max-width: 600px) {
  .device-guid,
  .device-model,
  .device-updated {
    display: none;
  }
}
</style>
