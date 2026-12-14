<script setup lang="ts">
import { computed, defineAsyncComponent, reactive, ref, toRef, useTemplateRef, watch } from 'vue'
import { apiErrorCode } from '../api/errors.ts'
import { emptyFilter } from '../api/filters.ts'
import { api } from '../api/http.ts'
import { fetchState } from '../api/state.ts'
import type {
  FileExport,
  LibraryDeleteRequest,
  LibraryItem,
  LibraryVersionGroup,
  LibraryVersionsRequest,
  LibraryVersionsResult,
  Selection,
  Hosting,
  HostingPreflight,
  State,
} from '../api/types.ts'
import { useActive, useAlive, useLatest } from '../composables/lifetime.ts'
import { unbindPackages } from '../composables/unbind.ts'
import { useReadError } from '../composables/useAction.ts'
import { useFileDrop } from '../composables/useFileDrop.ts'
import { useIpaImport } from '../composables/useIpaImport.ts'
import { useLibrary } from '../composables/useLibrary.ts'
import { useListScreen } from '../composables/useListScreen.ts'
import { errorText, t, useErrorMessage } from '../i18n/index.ts'
import { downloadFile } from '../platform/browser.ts'
import ConfirmationContent from '../components/ConfirmationContent.vue'
import Icon from '../components/Icon.vue'
import LibraryRow from '../components/LibraryRow.vue'
import ListMenu from '../components/ListMenu.vue'
import MenuButton from '../components/MenuButton.vue'
import MessageDialog from '../components/MessageDialog.vue'
import Modal from '../components/Modal.vue'
import SegmentedControl from '../components/SegmentedControl.vue'
import ToggleSwitch from '../components/ToggleSwitch.vue'
import AppTable from './AppTable.vue'
import ExportDialog from './ExportDialog.vue'
import HostingDialog from './HostingDialog.vue'
import HostingsView from './HostingsView.vue'
import { appColumns } from './columns.ts'
import {
  loadLibraryVersionPickerDialog,
  loadPackageDetailsDialog,
  loadHostingPrepareDialog,
  warm,
} from './lazy.ts'

const LibraryVersionPickerDialog = defineAsyncComponent(loadLibraryVersionPickerDialog)
const PackageDetailsDialog = defineAsyncComponent(loadPackageDetailsDialog)
const HostingPrepareDialog = defineAsyncComponent(loadHostingPrepareDialog)
const props = defineProps<{ state: State; systemNotice?: boolean; downloadsStarted?: number }>()
const emit = defineEmits<{ expired: []; state: [value: State] }>()
const section = defineModel<'downloads' | 'hosting'>('section', { required: true })
const alive = useAlive()
const active = useActive()
const hostingPoll = useLatest()
const { code: errorCode, message: error } = useErrorMessage()

const {
  importing,
  failures: importFailures,
  transfer: browserTransfer,
  upload,
  cancel: cancelBrowserImport,
} = useIpaImport(async (id, completed) => {
  if (completed) return list.reloadFromStart()
  list.clearPages()
  await list.load()
  list.deselect([id])
})
const list = reactive(
  useLibrary(
    { state: toRef(props, 'state'), error: useReadError(errorCode), active },
    importing,
    browserTransfer,
  ),
)
watch(
  () => props.downloadsStarted,
  () => void list.reloadFromStart(),
  { flush: 'sync' },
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
} = useListScreen<LibraryItem, 'import' | 'delete' | 'deleteAll'>(list, errorCode, () =>
  emit('expired'),
)

const columns = computed(() =>
  appColumns(['name', 'status', 'version', 'size', 'createdAt'], list.canSort),
)
const showingHostings = computed(() => section.value === 'hosting' && props.state.hostingCount > 0)
const sections = computed(() => [
  { value: 'downloads' as const, label: t.value.libraryFiles, icon: 'download' },
  {
    value: 'hosting' as const,
    label: t.value.activeHostings,
    icon: 'hosting',
    count: t.value.itemCount(props.state.hostingCount),
  },
])
const confirmation = computed(() => {
  if (dialog.value !== 'delete' && dialog.value !== 'deleteAll') return null
  const all = dialog.value === 'deleteAll'
  return {
    title: all ? t.value.confirmDeleteAll : t.value.confirmDelete,
    confirm: (stopHostings = false) =>
      remove(
        all
          ? {
              ids: [],
              filter: emptyFilter(),
            }
          : selection(),
        stopHostings,
      ),
  }
})
const dialogTitle = computed(() => {
  if (confirmation.value) return errorCode.value ? t.value.actionFailed : confirmation.value.title
  return dialog.value === 'import' ? t.value.importIpaTitle : t.value.more
})

function dismissMessage() {
  errorCode.value = notice.value = ''
  if (!importing.value) importFailures.value = []
}

function selection(ids = list.selectedIds()): Selection {
  return { ids, filter: null }
}

const canImport = computed(
  () =>
    !showingHostings.value &&
    (!props.state.mode.public || !!props.state.account || props.state.mode.service),
)
const fileInput = useTemplateRef<HTMLInputElement>('fileInput')

async function importFiles(files: File[]) {
  if (!canImport.value || busy.value || importing.value || !files.length) return
  closeDialog()
  notice.value = ''
  const sessionError = await upload(files)
  if (!alive()) return
  if (sessionError) emit('expired')
  list.clearPages()
  await list.load()
}

function pickFiles() {
  const input = fileInput.value!
  const files = [...(input.files ?? [])]
  input.value = ''
  void importFiles(files)
}

const fileDrop = useFileDrop({
  enabled: () => canImport.value,
  ready: () => !busy.value && !importing.value,
  drop: (files) => void importFiles(files),
})
watch(active, () => {
  fileDrop.reset()
  if (dialog.value === 'import') closeDialog()
})

const detailsTarget = ref<{ id: string; name: string; icon?: string } | null>(null)
const canViewDetails = computed(() => list.marked.size === 1 && list.readyIds.length === 1)

function openDetailsFor(row: { id: string; name: string; icon?: string }) {
  if (!row.id) return
  closeDialog()
  detailsTarget.value = { id: row.id, name: row.name, icon: row.icon }
}

function openDetails() {
  if (!canViewDetails.value) return
  const [id] = list.selectedIds()
  if (!id) return
  const row = list.rows.find((item) => item.id === id)
  openDetailsFor({ id, name: row?.name ?? '', icon: row?.icon })
}

const hosting = ref<Hosting | null>(null)
const prepareHosting = ref<{ selection: Selection; preflight: HostingPreflight } | null>(null)
const exportModal = ref<{ selection: Selection; preflight: HostingPreflight } | null>(null)
const versionPicker = ref<{
  mode: 'host' | 'export' | 'delete'
  groups: LibraryVersionGroup[]
  extraDeleteIds: string[]
} | null>(null)
const hostingsView = useTemplateRef('hostingsView')

async function syncHostings() {
  try {
    const next = await fetchState()
    if (!alive()) return
    emit('state', next)
    await hostingsView.value?.refresh()
  } catch (e) {
    if (alive()) errorCode.value = apiErrorCode(e)
  }
}

function reloadPackages() {
  list.clearPages()
  void list.load(true)
}

function canFastHost(preflight: HostingPreflight) {
  return preflight.items.every((item) => item.signature === 'ok' && item.fairPlay === 'open')
}

async function finishHostingStarted(started: Hosting, ids: string[]) {
  prepareHosting.value = null
  list.deselect([...ids, ...list.readyIds])
  section.value = 'hosting'
  hosting.value = started
  await syncHostings()
}

async function unbindUnlockable(
  requested: Selection,
  preflight: HostingPreflight,
): Promise<HostingPreflight> {
  const unlockIds = preflight.items
    .filter((item) => item.fairPlay === 'bound' && item.canUnbind && item.canManage)
    .map((item) => item.id)
  if (unlockIds.length === 0) return preflight
  const unbound = await unbindPackages(unlockIds, true)
  if (!alive() || unbound === 0) return preflight
  reloadPackages()
  return api.post<HostingPreflight>('/hostings/preflight', requested)
}

const mixedAction = ref<'host' | 'export' | null>(null)

async function performHost(ids: string[]) {
  const requested = selection(ids)
  let preflight = await api.post<HostingPreflight>('/hostings/preflight', requested)
  if (!alive()) return
  preflight = await unbindUnlockable(requested, preflight)
  if (!alive()) return
  if (!canFastHost(preflight)) {
    prepareHosting.value = { selection: requested, preflight }
    return
  }
  const started = await api.post<Hosting>('/hostings', {
    ids: requested.ids,
    filter: requested.filter,
    targetDsid: '',
  })
  if (!alive()) return
  await finishHostingStarted(started, requested.ids)
}

function runHost(ids: string[]) {
  if (props.state.mode.service) return
  return run(() => performHost(ids), 'host')
}

async function openVersionPicker(
  mode: 'host' | 'export' | 'delete',
  readyIds: string[],
  extraDeleteIds: string[] = [],
) {
  return run(async () => {
    const { groups } = await api.post<LibraryVersionsResult>('/library/versions', {
      ids: readyIds,
      mine: list.canFilterMine && list.mine,
    } satisfies LibraryVersionsRequest)
    if (!alive()) return
    dialog.value = null
    errorCode.value = ''
    if (!groups.some((group) => group.versions.length > 1)) {
      if (mode === 'host') return performHost(readyIds)
      if (mode === 'export') return performExport(readyIds)
      return openDialog('delete')
    }
    versionPicker.value = { mode, groups, extraDeleteIds }
  }, mode)
}

function startHosting() {
  if (props.state.mode.service || !chosen() || !list.canHost) return
  if (list.hasNonReadySelected) {
    dialog.value = null
    mixedAction.value = 'host'
    return
  }
  if (list.hasMultiVersionSelected) return openVersionPicker('host', list.readyIds)
  return runHost(list.readyIds)
}

function showHosting(active: Hosting) {
  hosting.value = active
  notice.value = ''
}

function hostingsStopped(ids: string[]) {
  if (hosting.value && ids.includes(hosting.value.id)) hosting.value = null
}

function hostingEnded() {
  hosting.value = null
  errorCode.value = ''
  void syncHostings()
}

// Each state poll re-reads the hosting session on screen, which may have ended elsewhere.
watch(
  () => props.state,
  async () => {
    const id = hosting.value?.id
    if (!id || busyTask.value === 'host') return
    const currentPoll = hostingPoll.start()
    try {
      const current = await api.get<Hosting>('/hostings/' + id)
      if (currentPoll() && alive() && hosting.value?.id === id) hosting.value = current
    } catch (e) {
      const ended = ['not_found', 'sign_in_required'].includes(apiErrorCode(e, ''))
      if (ended && currentPoll() && alive() && hosting.value?.id === id) hosting.value = null
    }
  },
)

async function performExport(ids: string[]) {
  const requested = selection(ids)
  let preflight = await api.post<HostingPreflight>('/hostings/preflight', requested)
  if (!alive()) return
  preflight = await unbindUnlockable(requested, preflight)
  if (!alive()) return
  const hasAttention = preflight.items.some(
    (item) => item.fairPlay === 'bound' || item.fairPlay === 'missing_license',
  )
  const hasPortable = preflight.items.some((item) => item.fairPlay === 'portable')
  if (!hasAttention && (!hasPortable || props.state.mode.service)) {
    const { url } = await api.post<FileExport>('/library/export', {
      ids: requested.ids,
      filter: requested.filter,
      mode: 'portable',
      targetDsid: '',
    })
    if (!alive()) return
    downloadFile(url)
    dialog.value = null
    return
  }
  dialog.value = null
  errorCode.value = ''
  exportModal.value = {
    selection: requested,
    preflight,
  }
}

function runExport(ids: string[]) {
  return run(() => performExport(ids), 'export')
}

function exportSelected() {
  if (!list.canHost) return
  if (list.hasNonReadySelected) {
    dialog.value = null
    mixedAction.value = 'export'
    return
  }
  if (list.hasMultiVersionSelected) return openVersionPicker('export', list.readyIds)
  return runExport(list.readyIds)
}

function confirmMixedAction() {
  const action = mixedAction.value
  mixedAction.value = null
  if (action === 'host') {
    if (list.hasMultiVersionSelected) return openVersionPicker('host', list.readyIds)
    return runHost(list.readyIds)
  }
  if (action === 'export') {
    if (list.hasMultiVersionSelected) return openVersionPicker('export', list.readyIds)
    return runExport(list.readyIds)
  }
}

function requestRemoval() {
  if (!chosen() || !list.canManage) return
  if (list.hasMultiVersionSelected) {
    const readySet = new Set(list.readyIds)
    const extraDeleteIds = list.selectedIds().filter((id) => !readySet.has(id))
    return openVersionPicker('delete', list.readyIds, extraDeleteIds)
  }
  openDialog('delete')
}

function confirmVersionPicker(ids: string[], stopHostings = false) {
  const mode = versionPicker.value?.mode
  if (!mode) return
  if (mode === 'delete') return remove(selection(ids), stopHostings)
  versionPicker.value = null
  if (mode === 'host') return runHost(ids)
  return runExport(ids)
}

function remove(input: Selection, stopHostings = false) {
  return run(
    async () => {
      const localId = browserTransfer.value?.id
      if (localId && (input.filter || input.ids.includes(localId))) {
        await cancelBrowserImport(localId)
        input.ids = input.ids.filter((id) => id !== localId)
      }
      if (input.filter || input.ids.length) {
        await api.post('/library/delete', {
          ids: input.ids,
          filter: input.filter,
          stopHostings,
        } satisfies LibraryDeleteRequest)
      }
      versionPicker.value = null
      closeDialog()
      list.setSelection([])
      list.clearPages()
      if (stopHostings) await syncHostings()
      if (!alive()) return
      await list.load()
    },
    stopHostings ? 'forceDelete' : 'delete',
  )
}

function cancelDownload(id: string) {
  return run(async () => {
    if (browserTransfer.value?.id === id) await cancelBrowserImport(id)
    else await api.post('/downloads/' + id + '/cancel')
    list.deselect([id])
    list.clearPages()
    await list.load(true)
  }, 'cancel:' + id)
}

function retryDownloads(ids: string[], task: string) {
  if (!ids.length) return
  return run(async () => {
    await api.post('/downloads/retry', { ids, filter: null } satisfies Selection)
    if (!alive()) return
    dialog.value = null
    list.deselect(ids)
    const next = await fetchState()
    if (!alive()) return
    emit('state', next)
    list.clearPages()
    await list.load(true)
  }, task)
}
</script>
<template>
  <main class="workspace">
    <section
      class="list-section"
      :class="{ 'import-dragging': fileDrop.dragging.value }"
      :aria-label="t.downloads"
      v-on="fileDrop.handlers"
    >
      <template v-if="state.hostingCount > 0">
        <SegmentedControl
          v-model="section"
          class="library-sections"
          :label="t.librarySections"
          :options="sections"
        />
        <HostingsView
          v-show="showingHostings"
          ref="hostingsView"
          :active="showingHostings && active"
          :state="state"
          :system-notice="systemNotice"
          @view="showHosting"
          @stopped="hostingsStopped"
          @changed="syncHostings"
        />
      </template>
      <AppTable
        v-show="!showingHostings"
        v-model:query="list.query"
        class="downloads-table"
        :list="list"
        :columns="columns"
        :label="t.downloads"
        :busy="busy"
        @toggle-all="toggleAll"
        @menu="openDialog('menu')"
      >
        <template #actions>
          <input
            ref="fileInput"
            type="file"
            accept=".ipa"
            multiple
            hidden
            :disabled="busy || importing || !canImport"
            :aria-label="t.importIpa"
            @change="pickFiles"
          />
          <button
            v-if="!state.mode.service"
            class="primary"
            :class="{ pending: busyTask === 'host' }"
            :disabled="busy || !list.canHost"
            :aria-busy="busyTask === 'host'"
            :aria-label="t.host"
            :title="t.host"
            @click="startHosting"
            @pointerenter="list.canHost && warm(loadHostingPrepareDialog)"
            @focus="list.canHost && warm(loadHostingPrepareDialog)"
          >
            <Icon name="hosting" :size="18" />
            <span>{{ t.host }}</span>
            <span v-if="list.readyIds.length">{{ t.countInParens(list.readyIds.length) }}</span>
          </button>
          <button
            class="desktop-only"
            :disabled="busy || !canViewDetails"
            :aria-label="t.details"
            :title="t.details"
            @click="openDetails"
            @pointerenter="canViewDetails && warm(loadPackageDetailsDialog)"
            @focus="canViewDetails && warm(loadPackageDetailsDialog)"
          >
            <Icon name="eye" :size="18" />
            <span>{{ t.details }}</span>
          </button>
          <button
            class="danger"
            :disabled="busy || !list.canManage"
            :aria-label="t.remove"
            :title="list.marked.size && !list.canManage ? t.errors.read_only : t.remove"
            @click="requestRemoval"
          >
            <Icon name="trash" :size="18" />
            <span>{{ t.remove }}</span>
          </button>
        </template>
        <template #before>
          <p v-if="state.storageError" class="notice" role="alert">
            {{ errorText(state.storageError) }}
          </p>
          <p v-if="list.backgroundError && !systemNotice && !errorCode" class="notice" role="alert">
            {{ errorText(list.backgroundError) }}
          </p>
          <div v-if="fileDrop.dragging.value" class="import-drop-overlay" aria-hidden="true">
            <Icon name="import" :size="32" />
            {{ t.dropIpa }}
          </div>
        </template>
        <template #empty>
          <strong>{{ list.query ? t.emptySearch : t.empty }}</strong>
          <p>{{ list.query ? t.emptySearch : t.downloadsEmpty }}</p>
        </template>
        <LibraryRow
          v-for="row in list.rows"
          :key="row.id"
          :row="row"
          :marked="list.marked.has(row.id)"
          :busy="busy"
          :canceling="busyTask === 'cancel:' + row.id"
          :can-retry="list.canRetryRow(row)"
          :retrying="busyTask === 'retry:' + row.id"
          @toggle="toggle(row)"
          @cancel="cancelDownload(row.id)"
          @retry="retryDownloads([row.id], 'retry:' + row.id)"
          @activate="row.status === 'done' && openDetailsFor(row)"
        />
      </AppTable>
    </section>
    <MessageDialog
      v-if="
        !dialog &&
        !mixedAction &&
        !versionPicker &&
        !hosting &&
        !prepareHosting &&
        !exportModal &&
        !detailsTarget &&
        (errorCode || notice || (!importing && importFailures.length))
      "
      :code="errorCode"
      :message="notice"
      :details="importing ? [] : importFailures"
      @close="dismissMessage"
    />
    <Modal v-if="dialog" :dismissible="!busy" :title="dialogTitle" @close="closeDialog">
      <ConfirmationContent
        v-if="confirmation"
        :action="t.remove"
        :busy="busy"
        :error="errorCode || (busyTask === 'forceDelete' ? 'hosted_files' : '')"
        @close="closeDialog"
        @confirm="confirmation.confirm(false)"
      >
        <p>{{ t.deleteText }}</p>
        <template #error-actions>
          <button
            v-if="errorCode === 'hosted_files' || busyTask === 'forceDelete'"
            type="button"
            class="danger"
            :disabled="busy"
            :aria-busy="busyTask === 'forceDelete'"
            @click="confirmation.confirm(true)"
          >
            <span v-if="busyTask === 'forceDelete'" class="spinner"></span>
            <Icon v-else name="stop" :size="18" />
            {{ t.stopHostingsAndDelete }}
          </button>
        </template>
      </ConfirmationContent>
      <div
        v-else-if="dialog === 'import'"
        class="import-picker"
        :class="{ 'import-dragging': fileDrop.dragging.value }"
        v-on="fileDrop.handlers"
      >
        <Icon name="import" :size="32" />
        <p v-if="fileDrop.dragging.value">{{ t.dropIpa }}</p>
        <p v-else>
          {{ t.importHint }}
          <span class="import-drop-hint">{{ t.importDropHint }}</span>
        </p>
        <div class="modal-actions">
          <button @click="closeDialog">{{ t.cancel }}</button>
          <button
            class="primary"
            :disabled="busy || importing || !canImport"
            @click="fileInput?.click()"
          >
            <Icon name="import" :size="18" />
            {{ t.chooseIpa }}
          </button>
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
        <ToggleSwitch v-if="list.canFilterMine" v-model="list.mine" :label="t.mineOnly" />
        <MenuButton
          icon="eye"
          class="mobile-only"
          :disabled="busy || !canViewDetails"
          @click="openDetails"
          @pointerenter="canViewDetails && warm(loadPackageDetailsDialog)"
          @focus="canViewDetails && warm(loadPackageDetailsDialog)"
        >
          {{ t.details }}
        </MenuButton>
        <MenuButton
          v-if="canImport"
          icon="import"
          :disabled="busy || importing"
          :busy="importing"
          @click="openDialog('import')"
        >
          {{ t.importIpa }}
        </MenuButton>
        <MenuButton
          v-if="list.canRetry"
          icon="refresh"
          :disabled="busy"
          :busy="busyTask === 'retry'"
          @click="retryDownloads(list.retryIds, 'retry')"
        >
          {{ t.retryDownload }} {{ t.countInParens(list.retryIds.length) }}
        </MenuButton>
        <MenuButton
          icon="download"
          :disabled="busy || !list.canHost"
          :busy="busyTask === 'export'"
          @click="exportSelected"
        >
          {{ t.exportIpa }}
        </MenuButton>
        <MenuButton
          icon="trash"
          class="danger"
          :disabled="busy || (!list.rows.length && !list.query)"
          @click="openDialog('deleteAll')"
        >
          {{ t.removeAll }}
        </MenuButton>
      </ListMenu>
    </Modal>
    <PackageDetailsDialog
      v-if="detailsTarget"
      :key="detailsTarget.id"
      :id="detailsTarget.id"
      :name="detailsTarget.name"
      :icon="detailsTarget.icon"
      :mine="list.canFilterMine && list.mine"
      :signed-in="Boolean(state.account)"
      :service-mode="state.mode.service"
      @updated="reloadPackages"
      @close="detailsTarget = null"
    />
    <LibraryVersionPickerDialog
      v-if="versionPicker"
      :mode="versionPicker.mode"
      :groups="versionPicker.groups"
      :extra-delete-ids="versionPicker.extraDeleteIds"
      :busy="busy"
      :busy-task="busyTask"
      :error="errorCode"
      @confirm="confirmVersionPicker"
      @change="errorCode = ''"
      @close="((versionPicker = null), (errorCode = ''))"
    />
    <HostingPrepareDialog
      v-if="prepareHosting && !state.mode.service"
      :selection="prepareHosting.selection"
      :initial-preflight="prepareHosting.preflight"
      :current-account="state.account"
      @started="finishHostingStarted($event, prepareHosting.selection.ids)"
      @updated="reloadPackages"
      @close="prepareHosting = null"
    />
    <Modal
      v-if="mixedAction"
      :dismissible="!busy"
      :title="t.mixedSelectionTitle"
      @close="mixedAction = null"
    >
      <div class="mixed-selection-warning">
        <p>
          {{
            mixedAction === 'host'
              ? t.mixedHostingWarning(list.readyIds.length, list.marked.size)
              : t.mixedExportWarning(list.readyIds.length, list.marked.size)
          }}
        </p>
        <div class="modal-actions">
          <button type="button" :disabled="busy" @click="mixedAction = null">{{ t.cancel }}</button>
          <button type="button" class="primary" :disabled="busy" @click="confirmMixedAction">
            {{ mixedAction === 'host' ? t.hostReadyOnly : t.exportReadyOnly }}
          </button>
        </div>
      </div>
    </Modal>
    <ExportDialog
      v-if="exportModal"
      :selection="exportModal.selection"
      :initial-preflight="exportModal.preflight"
      :service-mode="state.mode.service"
      @updated="reloadPackages"
      @close="exportModal = null"
    />
    <HostingDialog
      v-if="hosting"
      :key="hosting.id"
      :hosting="hosting"
      :error="errorCode"
      :public-mode="state.mode.public"
      @ended="hostingEnded"
      @close="((hosting = null), (errorCode = ''))"
    />
  </main>
</template>

<style>
.library-sections {
  margin: 0 auto var(--s3);
}
.mixed-selection-warning {
  display: grid;
  gap: var(--s4);
}
.mixed-selection-warning p {
  margin: 0;
}
.import-picker > svg {
  color: var(--muted);
  margin-bottom: var(--s3);
}
.import-drop-hint {
  display: none;
}
@media (hover: hover) and (pointer: fine) {
  .import-drop-hint {
    display: block;
    margin-top: var(--s2);
  }
}
.import-dragging {
  outline: 2px dashed var(--accent);
  outline-offset: 4px;
}
.import-drop-overlay {
  position: absolute;
  inset: 0;
  z-index: 5;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: var(--s3);
  background: var(--surface);
  border-radius: var(--r1);
  pointer-events: none;
}
</style>
