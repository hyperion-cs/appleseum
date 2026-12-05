<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { tagColorClass } from '../api/tagColors.ts'
import type { Tag } from '../api/types.ts'
import DataTable from '../components/DataTable.vue'
import Icon from '../components/Icon.vue'
import ListMenu from '../components/ListMenu.vue'
import MenuButton from '../components/MenuButton.vue'
import Modal from '../components/Modal.vue'
import TableRow from '../components/TableRow.vue'
import TableToolbar from '../components/TableToolbar.vue'
import type { TableColumn } from '../components/table.ts'
import { useClientPagination } from '../composables/useClientPagination.ts'
import { usePageSizing } from '../composables/usePageSizing.ts'
import type { BatchIpaItem } from '../composables/useStoreAddBatch.ts'
import { bytes, purchaseDate } from '../i18n/format.ts'
import { t } from '../i18n/index.ts'

const props = defineProps<{
  items: BatchIpaItem[]
  validCount: number
  pendingCount: number
  errorCount: number
  tags: Tag[]
  tagById: Map<string, Tag>
  controlsLocked: boolean
}>()

const emit = defineEmits<{
  'remove-items': [keys: string[]]
  'clear-all': []
  inspect: [key: string]
  'pick-tags': [key: string]
}>()

const batchQuery = ref('')
const batchSort = ref('added')
const batchDirection = ref<'asc' | 'desc'>('asc')
const batchSelected = ref(new Set<string>())
const batchMenu = ref(false)
const { limit: batchLimit, choosePageSize: chooseBatchPageSize } = usePageSizing(
  () => 'storeAddBatch',
)

const batchColumns = computed<TableColumn[]>(() => [
  { key: 'file', label: t.value.storeBatchColFile, class: 'batch-col-file' },
  { key: 'version', label: t.value.storeColVersion, class: 'batch-col-version' },
  { key: 'tags', label: t.value.storeColTags, class: 'batch-col-tags' },
  { key: 'size', label: t.value.storeColSize, class: 'batch-col-size' },
  { key: 'status', label: t.value.storeBatchColStatus, class: 'batch-col-status' },
])

function itemTitle(item: BatchIpaItem): string {
  return item.checkResult?.name || item.label
}

function itemVersionLabel(item: BatchIpaItem): string {
  const res = item.checkResult
  if (res?.version) {
    return res.build && res.build !== res.version ? `${res.version} (${res.build})` : res.version
  }
  const lib = item.libraryItem
  return lib?.version || t.value.noValue
}

function itemReleasedAt(item: BatchIpaItem): string {
  return item.checkResult?.releasedAt || item.libraryItem?.releasedAt || ''
}

function itemTags(item: BatchIpaItem): Tag[] {
  const out: Tag[] = []
  for (const tid of item.tagIds) {
    const tag = props.tagById.get(tid)
    if (tag) out.push(tag)
  }
  out.sort((a, b) => (b.weight ?? 0) - (a.weight ?? 0) || a.name.localeCompare(b.name))
  return out
}

function effectiveTagsLabel(item: BatchIpaItem): string {
  const list = itemTags(item)
  return list.length ? list.map((tag) => tag.name).join(', ') : t.value.storeTagEmptyCell
}

function hasItemWarnings(item: BatchIpaItem): boolean {
  return Boolean(item.checkResult?.warnings.length || item.checkResult?.needsRepack)
}

function isItemInspectable(item: BatchIpaItem): boolean {
  return (
    item.status === 'invalid' ||
    item.status === 'add_failed' ||
    item.status === 'duplicate_version' ||
    (item.status === 'valid' && hasItemWarnings(item))
  )
}

function itemStatusLabel(item: BatchIpaItem): string {
  switch (item.status) {
    case 'queued':
      return t.value.storeBatchStatusQueued
    case 'checking':
      return item.progress?.stage === 'transferring' && item.progress.percent !== undefined
        ? `${t.value.storeBatchStatusChecking} ${item.progress.percent}%`
        : t.value.storeBatchStatusChecking
    case 'valid':
      return hasItemWarnings(item) ? t.value.storeBatchStatusWarning : t.value.storeBatchStatusReady
    case 'duplicate_version':
      return t.value.storeBatchStatusDuplicate
    case 'invalid':
    case 'add_failed':
      return t.value.storeBatchStatusError
    case 'adding':
      return item.progress?.percent !== undefined
        ? `${t.value.storeBatchStatusAdding} ${item.progress.percent}%`
        : t.value.storeBatchStatusAdding
    case 'added':
      return t.value.storeBatchStatusAdded
  }
}

function itemStatusClass(item: BatchIpaItem): string {
  switch (item.status) {
    case 'valid':
      return hasItemWarnings(item) ? 'warning' : 'status-ok'
    case 'added':
      return 'status-ok'
    case 'duplicate_version':
      return 'warning'
    case 'invalid':
    case 'add_failed':
      return 'status-bad'
    default:
      return ''
  }
}

const filteredBatch = computed(() => {
  const needle = batchQuery.value.trim().toLowerCase()
  if (!needle) return props.items
  return props.items.filter((item) =>
    [
      item.label,
      item.checkResult?.name ?? '',
      item.checkResult?.bundleId ?? '',
      item.checkResult?.version ?? '',
      effectiveTagsLabel(item),
      itemStatusLabel(item),
    ]
      .join(' ')
      .toLowerCase()
      .includes(needle),
  )
})

const sortedBatch = computed(() => {
  if (batchSort.value === 'added') {
    return batchDirection.value === 'asc' ? filteredBatch.value : [...filteredBatch.value].reverse()
  }
  const dir = batchDirection.value === 'asc' ? 1 : -1
  return [...filteredBatch.value].sort((a, b) => {
    let cmp = 0
    if (batchSort.value === 'version') cmp = itemVersionLabel(a).localeCompare(itemVersionLabel(b))
    else if (batchSort.value === 'tags')
      cmp = effectiveTagsLabel(a).localeCompare(effectiveTagsLabel(b))
    else if (batchSort.value === 'size') cmp = a.size - b.size
    else if (batchSort.value === 'status')
      cmp = itemStatusLabel(a).localeCompare(itemStatusLabel(b))
    else cmp = itemTitle(a).localeCompare(itemTitle(b))
    return (cmp || a.key.localeCompare(b.key)) * dir
  })
})

const pager = useClientPagination(() => sortedBatch.value, {
  pageSize: batchLimit,
  choosePageSize: chooseBatchPageSize,
})

const removableBatchSelected = computed(() =>
  props.items.filter(
    (item) =>
      batchSelected.value.has(item.key) && item.status !== 'checking' && item.status !== 'adding',
  ),
)

const allFilteredBatchSelected = computed(
  () =>
    filteredBatch.value.length > 0 &&
    filteredBatch.value.every((item) => batchSelected.value.has(item.key)),
)
const someFilteredBatchSelected = computed(
  () =>
    filteredBatch.value.some((item) => batchSelected.value.has(item.key)) &&
    !allFilteredBatchSelected.value,
)

watch(
  () => props.items,
  (list) => {
    const keys = new Set(list.map((item) => item.key))
    const nextSel = new Set([...batchSelected.value].filter((key) => keys.has(key)))
    if (nextSel.size !== batchSelected.value.size) batchSelected.value = nextSel
  },
  { deep: false },
)

function changeBatchSort(key: string) {
  batchDirection.value = batchSort.value === key && batchDirection.value === 'asc' ? 'desc' : 'asc'
  batchSort.value = key
  pager.pageIndex.value = 0
}

function toggleBatchRow(key: string) {
  const next = new Set(batchSelected.value)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  batchSelected.value = next
}

function selectAllBatch() {
  const next = new Set(batchSelected.value)
  for (const item of filteredBatch.value) next.add(item.key)
  batchSelected.value = next
  batchMenu.value = false
}

function clearBatchSelection() {
  batchSelected.value = new Set()
  batchMenu.value = false
}

function toggleAllBatch() {
  if (props.controlsLocked) return
  if (batchSelected.value.size > 0) clearBatchSelection()
  else selectAllBatch()
}

function removeSelectedBatch() {
  const keys = removableBatchSelected.value.map((item) => item.key)
  if (!keys.length) return
  emit('remove-items', keys)
  batchSelected.value = new Set()
  batchMenu.value = false
}

function clearAllBatch() {
  emit('clear-all')
  batchSelected.value = new Set()
  batchMenu.value = false
}

function canPickTags(item: BatchIpaItem): boolean {
  return !props.controlsLocked && item.status !== 'added' && props.tags.length > 0
}
</script>

<template>
  <section class="batch-queue">
    <div class="batch-queue-header">
      <span class="muted batch-summary">
        {{ t.storeBatchSummary(validCount, pendingCount, errorCount) }}
      </span>
    </div>

    <DataTable
      :columns="batchColumns"
      :sort="batchSort"
      :direction="batchDirection"
      dense
      scrollable
      page-size-mode="fixed"
      :selection="{
        checked: allFilteredBatchSelected,
        partial: someFilteredBatchSelected,
        disabled: controlsLocked,
      }"
      :pagination="pager.pagination(controlsLocked)"
      :empty="!sortedBatch.length"
      :empty-text="batchQuery.trim() ? t.emptySearch : t.storeBatchEmpty"
      @sort="changeBatchSort"
      @toggle-all="toggleAllBatch"
      @page-size="pager.choosePageSize"
      @navigate="pager.navigate"
    >
      <template #toolbar>
        <TableToolbar
          v-model:query="batchQuery"
          :search-label="t.storeBatchSearch"
          menu
          mobile-menu
          @menu="batchMenu = true"
        >
          <button
            type="button"
            class="desktop-only danger"
            :disabled="controlsLocked || !removableBatchSelected.length"
            @click="removeSelectedBatch"
          >
            <Icon name="trash" :size="18" />
            <span>{{ t.storeBatchRemove(removableBatchSelected.length) }}</span>
          </button>
          <button
            type="button"
            class="desktop-only"
            :disabled="controlsLocked || !items.length"
            @click="clearAllBatch"
          >
            <span>{{ t.storeBatchClear }}</span>
          </button>
        </TableToolbar>
      </template>

      <TableRow
        v-for="item in pager.pagedItems.value"
        :key="item.key"
        selection
        selectable
        :selected="batchSelected.has(item.key)"
        :disabled="controlsLocked"
        :label="itemTitle(item)"
        @toggle="toggleBatchRow(item.key)"
      >
        <td class="app-cell batch-col-file">
          <div class="batch-file-stack">
            <strong>{{ itemTitle(item) }}</strong>
            <span v-if="item.checkResult?.bundleId" class="app-meta mono">
              {{ item.checkResult.bundleId }}
            </span>
            <span
              v-else-if="item.checkResult?.name && item.label !== item.checkResult.name"
              class="app-meta"
            >
              {{ item.label }}
            </span>
            <span class="mobile-only app-meta">
              {{
                [
                  itemVersionLabel(item),
                  itemReleasedAt(item) ? purchaseDate(itemReleasedAt(item)) : '',
                  bytes(item.size),
                ]
                  .filter(Boolean)
                  .join(' · ')
              }}
            </span>
            <div class="mobile-only batch-mobile-badges">
              <button
                v-if="isItemInspectable(item)"
                type="button"
                class="badge batch-status-badge batch-status-button"
                :class="itemStatusClass(item)"
                @click.stop="emit('inspect', item.key)"
              >
                <Icon
                  :name="
                    item.status === 'invalid' || item.status === 'add_failed'
                      ? 'xCircle'
                      : 'alertTriangle'
                  "
                  :size="14"
                />
                <span>{{ itemStatusLabel(item) }}</span>
              </button>
              <span v-else class="badge batch-status-badge" :class="itemStatusClass(item)">
                <span
                  v-if="item.status === 'checking' || item.status === 'adding'"
                  class="spinner mini-spinner"
                ></span>
                <span>{{ itemStatusLabel(item) }}</span>
              </span>
              <button
                type="button"
                class="batch-tags-button"
                :disabled="!canPickTags(item)"
                @click.stop="emit('pick-tags', item.key)"
              >
                <span v-if="itemTags(item).length" class="store-tag-list">
                  <span
                    v-for="tag in itemTags(item)"
                    :key="tag.id"
                    class="badge store-tag-badge"
                    :class="tagColorClass(tag.color)"
                  >
                    {{ tag.name }}
                  </span>
                </span>
                <span v-else class="badge">{{ t.storeTagEmptyCell }}</span>
              </button>
            </div>
          </div>
        </td>
        <td class="detail-cell batch-col-version">
          <div class="version-stack">
            <span>{{ itemVersionLabel(item) }}</span>
            <span v-if="itemReleasedAt(item)" class="app-meta">
              {{ purchaseDate(itemReleasedAt(item)) }}
            </span>
          </div>
        </td>
        <td class="detail-cell batch-col-tags">
          <button
            type="button"
            class="batch-tags-button"
            :disabled="!canPickTags(item)"
            @click.stop="emit('pick-tags', item.key)"
          >
            <span v-if="itemTags(item).length" class="store-tag-list">
              <span
                v-for="tag in itemTags(item)"
                :key="tag.id"
                class="badge store-tag-badge"
                :class="tagColorClass(tag.color)"
              >
                {{ tag.name }}
              </span>
            </span>
            <span v-else class="badge">{{ t.storeTagEmptyCell }}</span>
          </button>
        </td>
        <td class="detail-cell batch-col-size">{{ bytes(item.size) }}</td>
        <td class="detail-cell batch-col-status">
          <button
            v-if="isItemInspectable(item)"
            type="button"
            class="badge batch-status-badge batch-status-button"
            :class="itemStatusClass(item)"
            @click.stop="emit('inspect', item.key)"
          >
            <Icon
              :name="
                item.status === 'invalid' || item.status === 'add_failed'
                  ? 'xCircle'
                  : 'alertTriangle'
              "
              :size="14"
            />
            <span>{{ itemStatusLabel(item) }}</span>
          </button>
          <span v-else class="badge batch-status-badge" :class="itemStatusClass(item)">
            <span
              v-if="item.status === 'checking' || item.status === 'adding'"
              class="spinner mini-spinner"
            ></span>
            <span>{{ itemStatusLabel(item) }}</span>
          </span>
        </td>
      </TableRow>
    </DataTable>

    <Modal v-if="batchMenu" :title="t.more" @close="batchMenu = false">
      <ListMenu
        :columns="batchColumns"
        :sort="batchSort"
        :direction="batchDirection"
        error=""
        :busy="controlsLocked"
        :searching="!!batchQuery.trim()"
        :rows="sortedBatch.length"
        :selected="batchSelected.size"
        @sort="changeBatchSort"
        @select-all="selectAllBatch"
        @clear="clearBatchSelection"
      >
        <MenuButton
          icon="trash"
          class="danger mobile-only"
          :disabled="controlsLocked || !removableBatchSelected.length"
          @click="removeSelectedBatch"
        >
          {{ t.storeBatchRemove(removableBatchSelected.length) }}
        </MenuButton>
        <MenuButton
          icon="close"
          class="mobile-only"
          :disabled="controlsLocked || !items.length"
          @click="clearAllBatch"
        >
          {{ t.storeBatchClear }}
        </MenuButton>
      </ListMenu>
    </Modal>
  </section>
</template>

<style scoped>
.batch-queue {
  display: flex;
  flex-direction: column;
  gap: var(--s3);
}
.batch-queue-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--s2);
  flex-wrap: wrap;
}
.batch-summary {
  font-size: var(--xs);
}
.batch-queue :deep(td) {
  vertical-align: middle;
}
.batch-queue :deep(th.batch-col-file) {
  width: 34%;
}
.batch-queue :deep(th.batch-col-version) {
  width: 19%;
}
.batch-queue :deep(th.batch-col-tags) {
  width: 17%;
}
.batch-queue :deep(th.batch-col-size) {
  width: 12%;
}
.batch-queue :deep(th.batch-col-status) {
  width: 18%;
}
.batch-file-stack,
.version-stack {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  text-align: left;
  min-width: 0;
  gap: 2px;
}
.mono {
  font-family: ui-monospace, monospace;
}
.batch-status-badge {
  display: inline-flex;
  align-items: center;
  gap: var(--s1);
}
.batch-status-button {
  border: 1px solid currentColor;
  min-height: 28px;
  padding: var(--s1) var(--s2);
  font-size: var(--xs);
  font-weight: var(--medium);
  cursor: pointer;
}
.batch-status-button.status-bad:not(:disabled):hover {
  background: var(--danger-bg);
  text-decoration: underline;
}
.batch-status-button.warning:not(:disabled):hover {
  background: var(--warning-bg);
  text-decoration: underline;
}
.batch-tags-button {
  min-height: 28px;
  padding: 2px var(--s1);
  border: 1px solid transparent;
  border-radius: var(--r1);
  background: transparent;
  max-width: 100%;
  display: inline-flex;
  align-items: center;
  text-align: left;
}
.batch-tags-button:not(:disabled) {
  cursor: pointer;
}
.batch-tags-button:not(:disabled):hover {
  border-color: var(--accent);
}
.status-ok {
  background: var(--success-bg);
  color: var(--success);
}
.status-bad {
  background: var(--danger-bg);
  color: var(--danger);
}
.warning {
  background: var(--warning-bg);
  color: var(--warning);
}
.mini-spinner {
  width: 12px;
  height: 12px;
}
@media (max-width: 600px) {
  .batch-col-version,
  .batch-col-tags,
  .batch-col-size,
  .batch-col-status {
    display: none;
  }
  .mobile-only.batch-mobile-badges {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--s1);
    margin-top: var(--s1);
  }
}
</style>
