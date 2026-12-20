<script setup lang="ts">
import { computed, watch } from 'vue'
import type { HostingItem } from '../api/types.ts'
import { useClientPagination } from '../composables/useClientPagination.ts'
import { usePageSizing } from '../composables/usePageSizing.ts'
import { formatVersion, purchaseDate } from '../i18n/format.ts'
import { t } from '../i18n/index.ts'
import AppArtwork from '../components/AppArtwork.vue'
import DataTable from '../components/DataTable.vue'
import TableRow from '../components/TableRow.vue'
import type { TableColumn } from '../components/table.ts'

const props = defineProps<{
  hostingId: string
  items: HostingItem[]
}>()

const hasMimicry = computed(() => props.items.some((item) => Boolean(item.productId)))
const { limit, choosePageSize } = usePageSizing(() => 'versions')
const pager = useClientPagination(() => props.items, {
  pageSize: limit,
  choosePageSize,
})
const columns = computed<TableColumn[]>(() => [
  {
    key: 'name',
    label: t.value.hostingMimicryListTitle,
    class: 'hosting-list-col-name',
    sortable: false,
  },
])

watch(
  () => props.hostingId,
  () => {
    pager.pageIndex.value = 0
  },
)

function rowIcon(item: HostingItem): string {
  return item.productId ? item.bundleIcon : item.icon
}
function rowMimic(item: HostingItem): string {
  return item.productId && item.bundleName && item.bundleName !== item.name ? item.bundleName : ''
}
function rowMeta(item: HostingItem): string {
  const ver = formatVersion(item.version, item.minimumOs, '')
  return [item.releasedAt ? purchaseDate(item.releasedAt) : '', ver].filter(Boolean).join('; ')
}
</script>
<template>
  <div class="hosting-apps-section">
    <div class="hosting-apps-table-host">
      <DataTable
        :columns="columns"
        dense
        scrollable
        wrapper-class="hosting-apps-table-wrap"
        :aria-label="t.hostingMimicryListTitle"
        :empty="!items.length"
        :empty-text="t.noValue"
        :pagination="items.length > 1 ? { ...pager.pagination(false), pending: '' } : undefined"
        @page-size="pager.choosePageSize"
        @navigate="pager.navigate"
      >
        <TableRow v-for="item in pager.pagedItems.value" :key="item.id" :label="item.name">
          <td class="hosting-list-col-name">
            <div class="hosting-bundle-row">
              <AppArtwork :src="rowIcon(item)" class="hosting-bundle-icon" />
              <div class="hosting-bundle-info">
                <div class="hosting-row-title">
                  <strong>{{ item.name }}</strong>
                  <span v-if="rowMimic(item)" class="hosting-row-mimic">
                    → {{ rowMimic(item) }}
                  </span>
                </div>
                <small v-if="rowMeta(item)" class="muted tabular">{{ rowMeta(item) }}</small>
              </div>
            </div>
          </td>
        </TableRow>
      </DataTable>
    </div>
    <p v-if="hasMimicry" class="muted hosting-product-note">{{ t.storeProductMimicryNote }}</p>
  </div>
</template>
<style scoped>
.hosting-apps-section {
  display: grid;
  gap: var(--s2);
  min-width: 0;
}
.hosting-apps-table-host {
  min-width: 0;
}
.hosting-apps-table-host :deep(.hosting-apps-table-wrap) {
  overflow: auto;
  max-height: min(40vh, 260px);
}
.hosting-apps-table-host :deep(th.hosting-list-col-name) {
  width: auto;
}
.hosting-apps-table-host :deep(.page-size) {
  flex-wrap: wrap;
}
.hosting-bundle-row {
  display: flex;
  align-items: center;
  gap: var(--s2);
}
.hosting-bundle-icon {
  width: 24px;
  height: 24px;
  border-radius: 6px;
  flex-shrink: 0;
}
.hosting-bundle-icon :deep(svg) {
  width: 15px;
  height: 15px;
}
.hosting-bundle-info {
  display: grid;
  gap: 2px;
  min-width: 0;
  font-size: var(--sm);
}
.hosting-row-title {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  column-gap: var(--s1);
}
.hosting-bundle-info strong {
  font-weight: var(--medium);
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
}
.hosting-row-mimic {
  font-size: var(--xs);
  color: var(--muted);
  font-weight: var(--normal);
  overflow-wrap: anywhere;
}
.hosting-product-note {
  margin: 0;
  font-size: var(--xs);
  line-height: 1.45;
}
@media (max-width: 600px) {
  .hosting-apps-table-host :deep(tbody tr) {
    grid-template-columns: minmax(0, 1fr);
    padding: var(--s2) var(--s3);
  }
}
</style>
