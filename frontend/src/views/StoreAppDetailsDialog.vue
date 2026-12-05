<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { apiErrorCode, isAbort } from '../api/errors.ts'
import { api } from '../api/http.ts'
import { tagColorClass } from '../api/tagColors.ts'
import type {
  StoreAppVersions,
  StoreVersionOption,
  StoreVersionsRequest,
  StoreVersionsResult,
} from '../api/types.ts'
import { useLatest } from '../composables/lifetime.ts'
import { useClientPagination } from '../composables/useClientPagination.ts'
import { usePageSizing } from '../composables/usePageSizing.ts'
import { bytes, purchaseDate } from '../i18n/format.ts'
import { t } from '../i18n/index.ts'
import { deviceOs, osCompatibility, type OsCompatibility } from '../platform/device.ts'
import DataTable from '../components/DataTable.vue'
import Icon from '../components/Icon.vue'
import MessageContent from '../components/MessageContent.vue'
import Modal from '../components/Modal.vue'
import ModalAppHeader from '../components/ModalAppHeader.vue'
import TableRow from '../components/TableRow.vue'
import type { TableColumn } from '../components/table.ts'

const props = defineProps<{
  storeId: string
  bundleId: string
  name?: string
  icon?: string
}>()
const emit = defineEmits<{ close: [] }>()

const latest = useLatest()
const currentOs = deviceOs(navigator.userAgent, navigator.maxTouchPoints)
const { limit, choosePageSize } = usePageSizing(() => 'storeDetailsVersions')

const app = ref<StoreAppVersions | null>(null)
const loading = ref(false)
const loadError = ref('')
let detailsController: AbortController | null = null

onBeforeUnmount(() => {
  detailsController?.abort()
  detailsController = null
})

const compatibilityTitles = computed<Record<OsCompatibility, string | undefined>>(() => ({
  compatible: t.value.osCompatible,
  incompatible: t.value.osIncompatible,
  unknown: undefined,
}))

const versions = computed(() =>
  (app.value?.versions ?? []).map((ver) => ({
    ...ver,
    compatibility: osCompatibility(ver.minimumOs, currentOs),
  })),
)

const pager = useClientPagination(() => versions.value, {
  pageSize: limit,
  choosePageSize,
})

const columns = computed<TableColumn[]>(() => [
  { key: 'version', label: t.value.appVersion, class: 'sdet-col-version', sortable: false },
  {
    key: 'releasedAt',
    label: t.value.detailsReleased,
    class: 'sdet-col-released',
    sortable: false,
  },
  { key: 'minimumOs', label: t.value.minimumOs, class: 'sdet-col-os', sortable: false },
  { key: 'size', label: t.value.size, class: 'sdet-col-size', sortable: false },
  { key: 'cdHash', label: t.value.detailsCdHash, class: 'sdet-col-cdhash', sortable: false },
  { key: 'sha256', label: t.value.detailsSha256, class: 'sdet-col-sha256', sortable: false },
])

function sha256Title(ver: StoreVersionOption): string {
  const parts: string[] = []
  if (ver.sha256) parts.push(`${t.value.detailsSha256}: ${ver.sha256}`)
  if (ver.filePath) parts.push(`${t.value.detailsFilePath}: ${ver.filePath}`)
  return parts.join('\n')
}

async function loadDetails() {
  detailsController?.abort()
  const controller = new AbortController()
  detailsController = controller
  const current = latest.start()
  loading.value = true
  loadError.value = ''
  try {
    const result = await api.post<StoreVersionsResult>(
      '/store/versions',
      {
        storeId: props.storeId,
        ids: [props.bundleId],
      } satisfies StoreVersionsRequest,
      controller.signal,
    )
    if (!current()) return
    const item = result.apps.find((entry) => entry.bundleId === props.bundleId) ?? result.apps[0]
    if (!item) {
      loadError.value = 'not_found'
      return
    }
    app.value = item
  } catch (e) {
    if (current() && !isAbort(e)) loadError.value = apiErrorCode(e)
  } finally {
    if (detailsController === controller) detailsController = null
    if (current()) loading.value = false
  }
}

watch(
  () => [props.storeId, props.bundleId],
  () => {
    pager.pageIndex.value = 0
    void loadDetails()
  },
  { immediate: true },
)
</script>

<template>
  <Modal wide :title="app?.name || name || t.appDetails" @close="emit('close')">
    <p v-if="loading && !app" class="muted" role="status">{{ t.detailsLoading }}</p>
    <MessageContent v-else-if="loadError" :code="loadError" @close="emit('close')" />
    <div v-else-if="app" class="store-app-details" :aria-busy="loading">
      <ModalAppHeader
        v-if="app.icon || icon"
        :name="app.name || name || app.bundleId"
        :icon="app.icon || icon"
      />
      <div class="store-details-meta-card">
        <dl class="store-details-meta-row">
          <div class="store-details-meta-item">
            <dt>{{ t.detailsBundleId }}</dt>
            <dd class="mono">{{ app.bundleId }}</dd>
          </div>
          <div class="store-details-meta-item">
            <dt>{{ t.detailsDeveloper }}</dt>
            <dd>
              <a
                v-if="app.developerUrl"
                class="details-meta-link"
                :href="app.developerUrl"
                target="_blank"
                rel="noopener noreferrer"
              >
                {{ app.artistName || app.developerUrl }}
              </a>
              <template v-else>{{ app.artistName || t.noValue }}</template>
            </dd>
          </div>
          <div v-if="app.appId" class="store-details-meta-item store-details-meta-compact">
            <dt>{{ t.detailsAppId }}</dt>
            <dd class="mono tabular">{{ app.appId }}</dd>
          </div>
        </dl>
        <dl class="store-details-meta-row">
          <div class="store-details-meta-item">
            <dt>{{ t.detailsSource }}</dt>
            <dd :title="storeId">{{ t.detailsSourceStore }} ({{ storeId }})</dd>
          </div>
          <div class="store-details-meta-item store-details-meta-compact">
            <dt>{{ t.detailsTags }}</dt>
            <dd>
              <div v-if="app.tags.length" class="store-tag-list">
                <span
                  v-for="tag in app.tags"
                  :key="tag.id"
                  class="badge store-tag-badge"
                  :class="tagColorClass(tag.color)"
                >
                  {{ tag.name }}
                </span>
              </div>
              <template v-else>{{ t.detailsTagsNone }}</template>
            </dd>
          </div>
          <div class="store-details-meta-item store-details-meta-compact">
            <dt>{{ t.detailsVersionsCount }}</dt>
            <dd class="tabular">{{ versions.length }}</dd>
          </div>
        </dl>
        <dl v-if="app.aliases.length" class="store-details-meta-row">
          <div class="store-details-meta-item">
            <dt>{{ t.detailsAliases }}</dt>
            <dd>{{ app.aliases.join(', ') }}</dd>
          </div>
        </dl>
      </div>

      <section class="store-details-versions" :aria-label="t.detailsIndexVersions">
        <h3 class="store-details-heading">{{ t.detailsIndexVersions }}</h3>
        <DataTable
          :columns="columns"
          class="store-details-table"
          :aria-label="t.detailsIndexVersions"
          :empty="!versions.length"
          :empty-text="t.noValue"
          scrollable
          :pagination="{ ...pager.pagination(loading), pending: '' }"
          @page-size="pager.choosePageSize"
          @navigate="pager.navigate"
        >
          <TableRow v-for="ver in pager.pagedItems.value" :key="ver.cdHash" :label="ver.version">
            <td class="app-cell sdet-col-version">
              <div class="store-details-version-title">
                <strong>
                  {{ ver.version }}
                  <template v-if="ver.build && ver.build !== ver.version">
                    ({{ ver.build }})
                  </template>
                </strong>
                <span v-if="ver.latest" class="badge">{{ t.latestRelease }}</span>
                <span v-if="ver.inLibrary" class="badge downloaded-badge">
                  <Icon name="download" :size="14" />
                  {{ t.downloaded }}
                </span>
              </div>
              <span class="mobile-only app-meta store-details-mobile-facts">
                <span class="tabular">{{ bytes(ver.size) }}</span>
                <template v-if="ver.releasedAt">
                  ·
                  <span class="tabular">{{ purchaseDate(ver.releasedAt) }}</span>
                </template>
                <template v-if="ver.minimumOs">
                  ·
                  <span
                    class="store-details-os"
                    :class="'os-' + ver.compatibility"
                    :title="compatibilityTitles[ver.compatibility]"
                  >
                    {{ ver.minimumOs }}+
                    <Icon
                      v-if="ver.compatibility !== 'unknown'"
                      :name="ver.compatibility === 'compatible' ? 'check' : 'close'"
                      :size="14"
                    />
                  </span>
                </template>
              </span>
              <span class="mobile-only app-meta mono store-details-mobile-hashes">
                {{ t.detailsCdHash }}: {{ ver.cdHash.slice(0, 7) }}
                <template v-if="ver.sha256">
                  · {{ t.detailsSha256 }}: {{ ver.sha256.slice(0, 7) }}
                </template>
              </span>
            </td>
            <td class="detail-cell sdet-col-released">
              {{ ver.releasedAt ? purchaseDate(ver.releasedAt) : t.noValue }}
            </td>
            <td class="detail-cell sdet-col-os">
              <span
                class="store-details-os"
                :class="'os-' + ver.compatibility"
                :title="compatibilityTitles[ver.compatibility]"
              >
                {{ ver.minimumOs ? ver.minimumOs + '+' : t.noValue }}
                <Icon
                  v-if="ver.compatibility !== 'unknown'"
                  :name="ver.compatibility === 'compatible' ? 'check' : 'close'"
                  :size="14"
                />
              </span>
            </td>
            <td class="detail-cell sdet-col-size">{{ bytes(ver.size) }}</td>
            <td class="detail-cell sdet-col-cdhash">
              <code class="mono" :title="ver.cdHash">{{ ver.cdHash.slice(0, 7) }}</code>
            </td>
            <td class="detail-cell sdet-col-sha256">
              <code class="mono" :title="sha256Title(ver) || undefined">
                {{ ver.sha256 ? ver.sha256.slice(0, 7) : t.noValue }}
              </code>
            </td>
          </TableRow>
        </DataTable>
      </section>
    </div>
  </Modal>
</template>

<style scoped>
.store-app-details {
  display: flex;
  flex-direction: column;
  gap: var(--s4);
  font-size: var(--sm);
}
.store-details-meta-card {
  display: flex;
  flex-direction: column;
  background: var(--soft);
  border: 1px solid var(--subtle-line);
  border-radius: var(--r2);
}
.store-details-meta-row {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  align-items: flex-start;
  gap: var(--s3) var(--s6);
  margin: 0;
  padding: var(--s3) var(--s4);
}
.store-details-meta-row + .store-details-meta-row {
  border-top: 1px solid var(--subtle-line);
}
.store-details-meta-item {
  flex: 1 1 160px;
  min-width: 0;
}
.store-details-meta-compact {
  flex: 0 0 auto;
}
.store-details-meta-item dt {
  font-size: var(--sm);
  color: var(--muted);
  white-space: nowrap;
}
.store-details-meta-item dd {
  margin: var(--s1) 0 0;
  font-size: var(--sm);
  font-weight: var(--medium);
  user-select: text;
  overflow-wrap: anywhere;
}
.details-meta-link {
  color: var(--accent);
  text-decoration: none;
}
.details-meta-link:hover {
  text-decoration: underline;
}
.store-details-versions {
  display: grid;
  gap: var(--s2);
}
.store-details-heading {
  margin: 0;
  font-size: var(--sm);
  color: var(--muted);
  font-weight: var(--medium);
}
.store-details-version-title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--s1) var(--s2);
}
.store-details-os {
  display: inline-flex;
  align-items: center;
  gap: var(--s1);
  white-space: nowrap;
}
.os-compatible {
  color: var(--success);
}
.os-incompatible {
  color: var(--danger);
}
.tabular {
  font-variant-numeric: tabular-nums;
}
.mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  overflow-wrap: anywhere;
}
.store-details-table :deep(th.sdet-col-version) {
  width: 26%;
}
.store-details-table :deep(th.sdet-col-released) {
  width: 15%;
}
.store-details-table :deep(th.sdet-col-os) {
  width: 13%;
}
.store-details-table :deep(th.sdet-col-size) {
  width: 14%;
}
.store-details-table :deep(th.sdet-col-cdhash) {
  width: 16%;
}
.store-details-table :deep(th.sdet-col-sha256) {
  width: 16%;
}
@media (max-width: 600px) {
  .store-details-meta-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--s3);
  }
  .store-details-meta-item dt {
    white-space: normal;
  }
  .store-details-table :deep(tbody tr) {
    grid-template-columns: minmax(0, 1fr);
    padding: var(--s3);
  }
  .store-details-table :deep(td.sdet-col-version) {
    grid-column: 1 / -1;
  }
  .sdet-col-released,
  .sdet-col-os,
  .sdet-col-size,
  .sdet-col-cdhash,
  .sdet-col-sha256 {
    display: none;
  }
  .store-details-mobile-facts,
  .store-details-mobile-hashes {
    margin-top: var(--s1);
  }
}
</style>
