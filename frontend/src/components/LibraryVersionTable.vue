<script setup lang="ts">
import { computed, useId } from 'vue'
import type { LibraryVersion } from '../api/types.ts'
import { useClientPagination } from '../composables/useClientPagination.ts'
import { usePageSizing } from '../composables/usePageSizing.ts'
import { bytes, formatVersion, purchaseDate } from '../i18n/format.ts'
import { t } from '../i18n/index.ts'
import DataTable from './DataTable.vue'
import TableRow from './TableRow.vue'
import type { TableColumn } from './table.ts'

const props = defineProps<{
  versions: LibraryVersion[]
  mode: 'single' | 'multi'
  selected: string[]
  requireManage?: boolean
  busy?: boolean
}>()

const emit = defineEmits<{ toggle: [version: LibraryVersion] }>()

const radioName = 'library-version-' + useId()
const { limit, choosePageSize: setPageSize } = usePageSizing(() => 'versions')
const {
  pagedItems: pagedVersions,
  choosePageSize,
  navigate,
  pagination,
} = useClientPagination(() => props.versions, {
  pageSize: limit,
  choosePageSize: setPageSize,
})

const newestId = computed(() => props.versions[0]?.id ?? '')

const columns = computed<TableColumn[]>(() => [
  { key: 'version', label: t.value.appVersion },
  { key: 'size', label: t.value.detailsSize },
])

function versionLabel(v: LibraryVersion) {
  return formatVersion(v.version, v.minimumOs)
}

function isSelected(v: LibraryVersion) {
  return props.selected.includes(v.id)
}

function isDisabled(v: LibraryVersion) {
  return Boolean(props.busy || (props.requireManage && !v.canManage))
}

function mobileMeta(v: LibraryVersion) {
  return [v.releasedAt ? t.value.releasedOn(purchaseDate(v.releasedAt)) : '', bytes(v.size)]
    .filter(Boolean)
    .join(', ')
}
</script>

<template>
  <div class="library-version-table-host">
    <DataTable
      :columns="columns"
      class="library-version-table"
      :aria-label="mode === 'single' ? t.chooseVersion : t.chooseVersions"
      dense
      scrollable
      wrapper-class="library-version-table-wrap"
      :empty="!versions.length"
      :empty-text="t.noValue"
      :pagination="pagination(busy)"
      @page-size="choosePageSize"
      @navigate="navigate"
    >
      <TableRow
        v-for="v in pagedVersions"
        :key="v.id"
        :selected="isSelected(v)"
        :selectable="!isDisabled(v)"
        :disabled="isDisabled(v)"
        @toggle="emit('toggle', v)"
      >
        <td>
          <label class="library-version-option" :class="{ disabled: isDisabled(v) }">
            <input
              v-if="mode === 'single'"
              type="radio"
              :name="radioName"
              :checked="isSelected(v)"
              :disabled="isDisabled(v)"
              @change="emit('toggle', v)"
            />
            <input
              v-else
              type="checkbox"
              :checked="isSelected(v)"
              :disabled="isDisabled(v)"
              @change="emit('toggle', v)"
            />
            <span class="library-version-copy">
              <span class="library-version-head">
                <span class="tabular">{{ versionLabel(v) }}</span>
                <span v-if="v.id === newestId && versions.length > 1" class="badge">
                  {{ t.newestDownloaded }}
                </span>
                <span v-if="requireManage && !v.canManage" class="badge warning">
                  {{ t.readOnlyVersion }}
                </span>
              </span>
              <small v-if="v.releasedAt" class="desktop-only tabular">
                {{ t.releasedOn(purchaseDate(v.releasedAt)) }}
              </small>
              <small v-if="mobileMeta(v)" class="mobile-only tabular">{{ mobileMeta(v) }}</small>
            </span>
          </label>
        </td>
        <td class="library-version-size tabular">{{ bytes(v.size) }}</td>
      </TableRow>
    </DataTable>
  </div>
</template>

<style scoped>
.library-version-table-host {
  min-width: 0;
}
.library-version-table-host :deep(.library-version-table-wrap) {
  overflow: auto;
  max-height: min(55vh, 360px);
}
.library-version-table-host :deep(.library-version-table) {
  width: 100%;
  table-layout: fixed;
}
.library-version-table-host :deep(.library-version-table th:first-child) {
  width: 72%;
}
.library-version-table-host :deep(.library-version-table th:nth-child(2)) {
  width: 28%;
}
.library-version-table-host :deep(.page-size) {
  flex-wrap: wrap;
}
.library-version-option {
  display: flex;
  align-items: center;
  gap: var(--s3);
  min-height: 38px;
  cursor: pointer;
  font-size: var(--sm);
}
.library-version-option.disabled {
  cursor: default;
  opacity: 0.7;
}
.library-version-option input[type='radio'],
.library-version-option input[type='checkbox'] {
  width: 18px;
  height: 18px;
  min-height: 18px;
  margin: 0;
  padding: 0;
  flex-shrink: 0;
  accent-color: var(--accent);
}
.library-version-option input[type='radio'] {
  border-radius: 50%;
}
.library-version-copy {
  min-width: 0;
}
.library-version-head {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--s2);
  font-weight: var(--medium);
}
.library-version-option small {
  display: block;
  font-size: var(--xs);
  color: var(--muted);
}
@media (min-width: 601px) {
  .library-version-option small.mobile-only {
    display: none;
  }
}
.library-version-size {
  font-size: var(--xs);
  color: var(--muted);
  white-space: nowrap;
}
.tabular {
  font-variant-numeric: tabular-nums;
}
@media (max-width: 600px) {
  .library-version-table-host :deep(.library-version-table tbody tr) {
    grid-template-columns: minmax(0, 1fr);
    padding: var(--s2) var(--s3);
  }
  .library-version-table-host :deep(.library-version-size) {
    display: none;
  }
  .library-version-option {
    min-height: 0;
  }
  .library-version-option small.desktop-only {
    display: none;
  }
  .library-version-option small.mobile-only {
    display: block;
  }
}
</style>
