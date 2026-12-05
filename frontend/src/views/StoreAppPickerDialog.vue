<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { PageDirection } from '../api/pagination.ts'
import { storeIconUrl } from '../api/storeAdmin.ts'
import type { App } from '../api/types.ts'
import { usePageSizing } from '../composables/usePageSizing.ts'
import { t } from '../i18n/index.ts'
import DataTable from '../components/DataTable.vue'
import Icon from '../components/Icon.vue'
import ListMenu from '../components/ListMenu.vue'
import Modal from '../components/Modal.vue'
import TableRow from '../components/TableRow.vue'
import TableToolbar from '../components/TableToolbar.vue'
import type { TableColumn } from '../components/table.ts'

const props = defineProps<{
  owner: string
  repo: string
  apps: App[]
  busy?: boolean
}>()
const emit = defineEmits<{ close: []; confirm: [bundleIds: string[]] }>()

const query = ref('')
const sort = ref('name')
const direction = ref<'asc' | 'desc'>('asc')
const pageIndex = ref(0)
const selected = ref(new Set<string>())
const menu = ref(false)
const { limit, choosePageSize } = usePageSizing(() => 'storePickApps')

const columns = computed<TableColumn[]>(() => [
  { key: '_pick', label: '', sortable: false, class: 'check-col' },
  { key: 'name', label: t.value.storeColApp, class: 'picker-app' },
  { key: 'bundleId', label: 'Bundle ID', class: 'picker-bundle' },
  { key: 'versions', label: t.value.storeColVersions, class: 'picker-versions' },
])

const sortColumns = computed(() => columns.value.slice(1))

const filtered = computed(() => {
  const needle = query.value.trim().toLowerCase()
  if (!needle) return props.apps
  return props.apps.filter((app) =>
    [app.name, app.bundleId, app.artistName, app.appId ? String(app.appId) : '']
      .join(' ')
      .toLowerCase()
      .includes(needle),
  )
})

const sorted = computed(() => {
  const dir = direction.value === 'asc' ? 1 : -1
  return [...filtered.value].sort((a, b) => {
    let cmp = 0
    if (sort.value === 'bundleId') cmp = a.bundleId.localeCompare(b.bundleId)
    else if (sort.value === 'versions') cmp = a.versions.length - b.versions.length
    else cmp = a.name.localeCompare(b.name)
    return (cmp || a.bundleId.localeCompare(b.bundleId)) * dir
  })
})

const pageCount = computed(() => Math.max(1, Math.ceil(sorted.value.length / limit.value)))
const pageRows = computed(() => {
  const start = pageIndex.value * limit.value
  return sorted.value.slice(start, start + limit.value)
})

watch(pageCount, () => {
  if (pageIndex.value >= pageCount.value) pageIndex.value = pageCount.value - 1
})

watch(query, () => {
  pageIndex.value = 0
})

watch(
  () => props.apps,
  (list) => {
    const valid = new Set(list.map((app) => app.bundleId))
    const next = new Set([...selected.value].filter((id) => valid.has(id)))
    if (next.size !== selected.value.size) selected.value = next
  },
)

function changeSort(key: string) {
  if (key === '_pick') return
  direction.value = sort.value === key && direction.value === 'asc' ? 'desc' : 'asc'
  sort.value = key
  pageIndex.value = 0
}

function toggle(bundleId: string) {
  if (props.busy) return
  const next = new Set(selected.value)
  if (next.has(bundleId)) next.delete(bundleId)
  else next.add(bundleId)
  selected.value = next
}

function selectAllMatching() {
  const next = new Set(selected.value)
  for (const app of filtered.value) next.add(app.bundleId)
  selected.value = next
  menu.value = false
}

function clearSelection() {
  selected.value = new Set()
  menu.value = false
}

function navigate(dir: PageDirection) {
  if (dir === 'previous' && pageIndex.value > 0) pageIndex.value -= 1
  if (dir === 'next' && pageIndex.value + 1 < pageCount.value) pageIndex.value += 1
}

function changePageSize(size: number) {
  choosePageSize(size)
  pageIndex.value = 0
}

function submit() {
  if (!selected.value.size || props.busy) return
  const picked = props.apps
    .filter((app) => selected.value.has(app.bundleId))
    .map((app) => app.bundleId)
  emit('confirm', picked)
}
</script>

<template>
  <Modal :title="t.storePickAppsTitle" wide :dismissible="!busy" @close="$emit('close')">
    <div class="picker-dialog">
      <DataTable
        class="picker-table"
        :columns="columns"
        :sort="sort"
        :direction="direction"
        :pagination="{
          size: limit,
          total: filtered.length,
          previous: pageIndex > 0,
          next: pageIndex + 1 < pageCount,
          disabled: busy,
        }"
        :empty="!filtered.length"
        :empty-text="query.trim() ? t.emptySearch : t.storePickAppsEmpty"
        @sort="changeSort"
        @page-size="changePageSize"
        @navigate="navigate"
      >
        <template #toolbar>
          <TableToolbar
            v-model:query="query"
            :search-label="t.storeAppsSearch"
            menu
            mobile-menu
            @menu="menu = true"
          >
            <button
              type="button"
              class="desktop-only"
              :disabled="busy || !filtered.length"
              @click="selectAllMatching"
            >
              <Icon name="selectAll" :size="18" />
              <span>{{ query.trim() ? t.found : t.all }}</span>
            </button>
            <button
              type="button"
              class="desktop-only"
              :disabled="busy || !selected.size"
              @click="clearSelection"
            >
              <Icon name="deselectAll" :size="18" />
              <span>{{ t.clear }}</span>
            </button>
          </TableToolbar>
        </template>

        <TableRow
          v-for="app in pageRows"
          :key="app.bundleId"
          selection
          selectable
          :selected="selected.has(app.bundleId)"
          :disabled="busy"
          :label="app.name"
          @toggle="toggle(app.bundleId)"
        >
          <td class="app-cell picker-app">
            <div class="app-summary">
              <img
                v-if="app.icon"
                :src="storeIconUrl(owner, repo, app.icon)"
                alt=""
                width="36"
                height="36"
                class="picker-icon"
              />
              <div v-else class="picker-icon-placeholder">
                <Icon name="app" :size="18" />
              </div>
              <div class="picker-app-text">
                <strong>{{ app.name }}</strong>
                <span class="mobile-only app-meta mono">{{ app.bundleId }}</span>
                <span class="mobile-only app-meta">
                  {{ t.storeVersionsCount(app.versions.length) }}
                </span>
              </div>
            </div>
          </td>
          <td class="detail-cell mono picker-bundle">{{ app.bundleId }}</td>
          <td class="detail-cell picker-versions">
            {{ t.storeVersionsCount(app.versions.length) }}
          </td>
        </TableRow>
      </DataTable>

      <div class="modal-actions">
        <button type="button" :disabled="busy" @click="$emit('close')">
          {{ t.cancel }}
        </button>
        <button type="button" class="primary" :disabled="busy || !selected.size" @click="submit">
          <Icon name="plus" :size="18" />
          {{ t.storePickAppsAction(selected.size) }}
        </button>
      </div>
    </div>

    <Modal v-if="menu" :title="t.more" @close="menu = false">
      <ListMenu
        :columns="sortColumns"
        :sort="sort"
        :direction="direction"
        error=""
        :busy="Boolean(busy)"
        :searching="!!query.trim()"
        :rows="filtered.length"
        :selected="selected.size"
        @sort="changeSort"
        @select-all="selectAllMatching"
        @clear="clearSelection"
      />
    </Modal>
  </Modal>
</template>

<style scoped>
.picker-dialog {
  display: flex;
  flex-direction: column;
  gap: var(--s3);
}
.picker-dialog :deep(th.picker-app) {
  width: 44%;
}
.picker-dialog :deep(th.picker-bundle) {
  width: 38%;
}
.picker-dialog :deep(th.picker-versions) {
  width: 12%;
}
.picker-icon,
.picker-icon-placeholder {
  width: 36px;
  height: 36px;
  border-radius: var(--r1);
  flex-shrink: 0;
}
.picker-icon {
  object-fit: cover;
}
.picker-icon-placeholder {
  background: var(--soft);
  color: var(--muted);
  display: grid;
  place-items: center;
}
.picker-app-text {
  display: flex;
  flex-direction: column;
  min-width: 0;
}
.mono {
  font-family: ui-monospace, monospace;
}
@media (max-width: 600px) {
  .picker-bundle,
  .picker-versions {
    display: none;
  }
}
</style>
