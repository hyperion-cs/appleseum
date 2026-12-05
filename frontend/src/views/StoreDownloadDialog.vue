<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { apiErrorCode, isAbort } from '../api/errors.ts'
import { api } from '../api/http.ts'
import type {
  StoreAppVersions,
  StoreDownloadVersion,
  StoreVersionOption,
  StoreVersionsRequest,
  StoreVersionsResult,
} from '../api/types.ts'
import { useLatest } from '../composables/lifetime.ts'
import { useClientPagination } from '../composables/useClientPagination.ts'
import { usePageSizing } from '../composables/usePageSizing.ts'
import { bytes, purchaseDate } from '../i18n/format.ts'
import { errorText, t } from '../i18n/index.ts'
import { deviceOs, osCompatibility, type OsCompatibility } from '../platform/device.ts'
import ChoiceSelect from '../components/ChoiceSelect.vue'
import DataTable from '../components/DataTable.vue'
import Icon from '../components/Icon.vue'
import Modal from '../components/Modal.vue'
import ModalAppHeader from '../components/ModalAppHeader.vue'
import TableRow from '../components/TableRow.vue'
import './downloadPicker.css'

const props = defineProps<{
  storeId: string
  ids: string[]
  names: Record<string, string>
  icons?: Record<string, string>
  busy: boolean
  error: string
}>()
const emit = defineEmits<{ close: []; confirm: [versions: StoreDownloadVersion[]] }>()

const latest = useLatest()
const currentOs = deviceOs(navigator.userAgent, navigator.maxTouchPoints)
const { limit, choosePageSize } = usePageSizing(() => 'storeDownloadVersions')

const specific = ref(false)
const bundleId = ref(props.ids[0] ?? '')
const apps = ref<StoreAppVersions[]>([])
const loading = ref(false)
const loadErrorCode = ref('')
const choices = ref<Record<string, { cdHash: string; label: string }>>({})
let loadController: AbortController | null = null

onBeforeUnmount(() => {
  loadController?.abort()
  loadController = null
})

const compatibilityTitles = computed<Record<OsCompatibility, string | undefined>>(() => ({
  compatible: t.value.osCompatible,
  incompatible: t.value.osIncompatible,
  unknown: undefined,
}))

const activeApp = computed(
  () => apps.value.find((app) => app.bundleId === bundleId.value) ?? apps.value[0] ?? null,
)
const appOptions = computed(() =>
  (apps.value.length ? apps.value.map((app) => app.bundleId) : props.ids).map((id) => {
    const app = apps.value.find((item) => item.bundleId === id)
    return { value: id, label: app?.name || props.names[id] || id }
  }),
)
const activeVersions = computed(() =>
  (activeApp.value?.versions ?? []).map((ver) => ({
    ...ver,
    compatibility: osCompatibility(ver.minimumOs, currentOs),
  })),
)
const pager = useClientPagination(() => activeVersions.value, {
  pageSize: limit,
  choosePageSize,
})
const columns = computed(() => [
  { key: 'version', label: t.value.appVersion },
  { key: 'minimumOs', label: t.value.minimumOs },
])

function versionMeta(item: StoreVersionOption): string {
  const parts: string[] = []
  if (item.build && item.build !== item.version) parts.push(t.value.storeVersionBuild(item.build))
  if (item.releasedAt) parts.push(t.value.releasedOn(purchaseDate(item.releasedAt)))
  if (item.latest) {
    const label = t.value.latestRelease
    parts.push(parts.length ? `${label.slice(0, 1).toLowerCase()}${label.slice(1)}` : label)
  }
  return parts.join('; ')
}

function pickVersion(ver: StoreVersionOption) {
  if (ver.inLibrary || loading.value || props.busy) return
  choices.value = {
    ...choices.value,
    [bundleId.value]: {
      cdHash: ver.cdHash,
      label: ver.build && ver.build !== ver.version ? `${ver.version} (${ver.build})` : ver.version,
    },
  }
}

function finish(): StoreDownloadVersion[] {
  if (!specific.value) return []
  return Object.entries(choices.value).map(([id, choice]) => ({
    bundleId: id,
    cdHash: choice.cdHash,
  }))
}

async function loadVersions() {
  if (!props.ids.length) return
  loadController?.abort()
  const controller = new AbortController()
  loadController = controller
  const current = latest.start()
  loading.value = true
  loadErrorCode.value = ''
  try {
    const result = await api.post<StoreVersionsResult>(
      '/store/versions',
      {
        storeId: props.storeId,
        ids: props.ids,
      } satisfies StoreVersionsRequest,
      controller.signal,
    )
    if (!current()) return
    apps.value = result.apps
    if (!result.apps.some((app) => app.bundleId === bundleId.value)) {
      bundleId.value = result.apps[0]?.bundleId ?? props.ids[0] ?? ''
    }
  } catch (e) {
    if (current() && !isAbort(e)) loadErrorCode.value = apiErrorCode(e)
  } finally {
    if (loadController === controller) loadController = null
    if (current()) loading.value = false
  }
}

watch(
  () => [props.storeId, props.ids.join(',')],
  () => {
    apps.value = []
    choices.value = {}
    bundleId.value = props.ids[0] ?? ''
    pager.pageIndex.value = 0
    if (specific.value) void loadVersions()
  },
)

watch(specific, (on) => {
  if (on && !apps.value.length && !loading.value) {
    void loadVersions()
  }
})

watch(bundleId, () => {
  pager.pageIndex.value = 0
})
</script>

<template>
  <Modal :title="t.download" :dismissible="!busy" @close="emit('close')">
    <div class="download-picker">
      <ModalAppHeader
        v-if="ids.length === 1"
        :name="activeApp?.name || names[bundleId] || bundleId"
        :icon="activeApp?.icon || icons?.[bundleId]"
      />
      <fieldset class="download-mode" :disabled="busy" :aria-label="t.downloadVersion">
        <label>
          <input v-model="specific" type="radio" :value="false" name="store-download-mode" />
          {{ t.latestVersion }}
        </label>
        <label>
          <input v-model="specific" type="radio" :value="true" name="store-download-mode" />
          {{ t.specificVersion }}
        </label>
      </fieldset>
      <template v-if="specific">
        <ChoiceSelect
          v-if="ids.length > 1"
          v-model="bundleId"
          :options="appOptions"
          :label="t.name"
          :disabled="busy || loading"
        />
        <div class="version-selection">
          <span>
            {{ t.selectedVersion }}:
            <strong>{{ choices[bundleId]?.label ?? t.versionNotSelected }}</strong>
          </span>
        </div>
        <p v-if="ids.length > 1" class="muted">{{ t.otherAppsLatest }}</p>
        <DataTable
          :columns="columns"
          class="version-table"
          :aria-label="t.specificVersion"
          :aria-busy="loading"
          :inert="busy"
          :loading="loading"
          :empty="!!loadErrorCode || !pager.pagedItems.value.length"
          :empty-text="t.noValue"
          wrapper-class="version-table-wrap"
          scrollable
          :pagination="{ ...pager.pagination(loading || busy), pending: '' }"
          @page-size="pager.choosePageSize"
          @navigate="pager.navigate"
        >
          <template #loading>
            <span class="version-loading">
              <span>
                <span class="spinner" aria-hidden="true"></span>
                {{ t.loadingVersions }}
              </span>
            </span>
          </template>
          <TableRow
            v-for="item in pager.pagedItems.value"
            :key="item.cdHash"
            :selectable="!(item.inLibrary || loading || busy)"
            :selected="choices[bundleId]?.cdHash === item.cdHash"
            @toggle="pickVersion(item)"
          >
            <td>
              <label class="version-option">
                <input
                  type="radio"
                  :name="'store-version-' + bundleId"
                  :checked="choices[bundleId]?.cdHash === item.cdHash"
                  :disabled="item.inLibrary || loading || busy"
                  @change="pickVersion(item)"
                />
                <span>
                  <span class="version-label">
                    {{ item.version }}
                    <span v-if="item.inLibrary" class="badge downloaded-badge">
                      {{ t.downloaded }}
                    </span>
                  </span>
                  <small v-if="versionMeta(item)">{{ versionMeta(item) }}</small>
                </span>
              </label>
            </td>
            <td class="version-os-cell">
              <span class="mobile-only version-os-label">{{ t.minimumOs }}:</span>
              <span
                class="minimum-os"
                :class="'os-' + item.compatibility"
                :title="compatibilityTitles[item.compatibility]"
              >
                {{ item.minimumOs ? item.minimumOs + '+' : t.noValue }}
                <Icon
                  v-if="item.compatibility !== 'unknown'"
                  :name="item.compatibility === 'compatible' ? 'check' : 'close'"
                  :size="14"
                />
              </span>
              <span v-if="item.size > 0" class="version-size">{{ bytes(item.size) }}</span>
            </td>
          </TableRow>
        </DataTable>
        <div v-if="loadErrorCode" class="version-error" role="alert">
          <p>{{ errorText(loadErrorCode) }}</p>
          <button :disabled="loading || busy" @click="loadVersions">
            {{ t.retryVersions }}
          </button>
        </div>
      </template>
      <p v-if="error" class="error" role="alert">{{ error }}</p>
      <div class="modal-actions">
        <button :disabled="busy" @click="emit('close')">{{ t.cancel }}</button>
        <button
          class="primary"
          :class="{ pending: busy }"
          :disabled="busy || (specific && !Object.keys(choices).length)"
          :aria-busy="busy"
          @click="emit('confirm', finish())"
        >
          <span v-if="busy" class="spinner"></span>
          <Icon v-else name="download" :size="18" />
          {{ t.download }}
        </button>
      </div>
    </div>
  </Modal>
</template>
