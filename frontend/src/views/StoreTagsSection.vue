<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { PageDirection } from '../api/pagination.ts'
import { tagColorClass } from '../api/tagColors.ts'
import type { App, StoreOverview, StoreTagSaveRequest, Tag } from '../api/types.ts'
import { usePageSizing } from '../composables/usePageSizing.ts'
import { t } from '../i18n/index.ts'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import DataTable from '../components/DataTable.vue'
import Icon from '../components/Icon.vue'
import ListMenu from '../components/ListMenu.vue'
import MenuButton from '../components/MenuButton.vue'
import Modal from '../components/Modal.vue'
import TableRow from '../components/TableRow.vue'
import TableToolbar from '../components/TableToolbar.vue'
import type { TableColumn } from '../components/table.ts'
import StoreTagEditDialog from './StoreTagEditDialog.vue'

const maxAppsPreview = 2
const maxAliasesPreview = 3

const props = defineProps<{
  owner: string
  repo: string
  tags: Tag[]
  apps: App[]
  appsByTagId: Map<string, App[]>
  busy: boolean
  saveTag: (req: StoreTagSaveRequest) => Promise<StoreOverview | null>
  deleteTag: (tagId: string) => Promise<StoreOverview | null>
}>()

const query = ref('')
const sort = ref('weight')
const direction = ref<'asc' | 'desc'>('desc')
const pageIndex = ref(0)
const selected = ref(new Set<string>())
const menu = ref(false)
const editorOpen = ref(false)
const editingId = ref<string | null>(null)
const deleteTargets = ref<string[]>([])
const { limit, choosePageSize } = usePageSizing(() => 'storeTags')

const columns = computed<TableColumn[]>(() => [
  { key: 'name', label: t.value.storeColTagName, class: 'tag-col-name' },
  { key: 'weight', label: t.value.storeColTagWeight, class: 'tag-col-weight' },
  { key: 'apps', label: t.value.storeColApps, class: 'tag-col-apps' },
  { key: 'aliases', label: t.value.storeColAliases, class: 'tag-col-aliases' },
])

function tagApps(tagId: string): App[] {
  return props.appsByTagId.get(tagId) ?? []
}

const editingTag = computed(() =>
  editingId.value ? (props.tags.find((tag) => tag.id === editingId.value) ?? null) : null,
)

const tagNameById = computed(() => {
  const map = new Map<string, string>()
  for (const tag of props.tags) map.set(tag.id, tag.name)
  return map
})

const filtered = computed(() => {
  const needle = query.value.trim().toLowerCase()
  if (!needle) return props.tags
  return props.tags.filter((tag) => {
    const attached = tagApps(tag.id)
    return [
      tag.name,
      ...(tag.aliases ?? []),
      ...attached.map((app) => app.bundleId),
      ...attached.map((app) => app.name),
    ]
      .join(' ')
      .toLowerCase()
      .includes(needle)
  })
})

const sorted = computed(() => {
  const dir = direction.value === 'asc' ? 1 : -1
  return [...filtered.value].sort((a, b) => {
    let cmp = 0
    if (sort.value === 'weight') cmp = (a.weight ?? 0) - (b.weight ?? 0)
    else if (sort.value === 'apps') cmp = tagApps(a.id).length - tagApps(b.id).length
    else if (sort.value === 'aliases') cmp = (a.aliases?.length ?? 0) - (b.aliases?.length ?? 0)
    else cmp = a.name.localeCompare(b.name)
    return cmp !== 0 ? cmp * dir : a.name.localeCompare(b.name)
  })
})

const pageCount = computed(() => Math.max(1, Math.ceil(sorted.value.length / limit.value)))
const pageRows = computed(() => {
  const start = pageIndex.value * limit.value
  return sorted.value.slice(start, start + limit.value)
})

const allFilteredSelected = computed(
  () => filtered.value.length > 0 && filtered.value.every((tag) => selected.value.has(tag.id)),
)
const someFilteredSelected = computed(() => selected.value.size > 0 && !allFilteredSelected.value)

watch(pageCount, () => {
  if (pageIndex.value >= pageCount.value) pageIndex.value = pageCount.value - 1
})

watch(query, () => {
  pageIndex.value = 0
})

watch(
  () => props.tags,
  (list) => {
    const valid = new Set(list.map((tag) => tag.id))
    const next = new Set([...selected.value].filter((id) => valid.has(id)))
    if (next.size !== selected.value.size) selected.value = next
  },
)

function changeSort(key: string) {
  direction.value = sort.value === key && direction.value === 'asc' ? 'desc' : 'asc'
  sort.value = key
  pageIndex.value = 0
}

function toggle(id: string) {
  if (props.busy) return
  const next = new Set(selected.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  selected.value = next
}

function selectAll() {
  selected.value = new Set(filtered.value.map((tag) => tag.id))
  menu.value = false
}

function clearSelection() {
  selected.value = new Set()
  menu.value = false
}

function toggleAll() {
  if (props.busy) return
  if (selected.value.size > 0) clearSelection()
  else selectAll()
}

function navigate(dir: PageDirection) {
  if (dir === 'previous' && pageIndex.value > 0) pageIndex.value -= 1
  if (dir === 'next' && pageIndex.value + 1 < pageCount.value) pageIndex.value += 1
}

function changePageSize(size: number) {
  choosePageSize(size)
  pageIndex.value = 0
}

function openCreate() {
  menu.value = false
  editingId.value = null
  editorOpen.value = true
}

function openEdit(id: string) {
  menu.value = false
  editingId.value = id
  editorOpen.value = true
}

function editSelected() {
  if (selected.value.size !== 1) return
  const [id] = [...selected.value]
  if (id) openEdit(id)
}

function askDeleteSelected() {
  if (!selected.value.size) return
  menu.value = false
  deleteTargets.value = [...selected.value]
}

async function confirmDelete() {
  if (!deleteTargets.value.length || props.busy) return
  const targets = [...deleteTargets.value]
  for (const id of targets) {
    const next = await props.deleteTag(id)
    if (!next) return
    deleteTargets.value = deleteTargets.value.filter((targetId) => targetId !== id)
  }
  selected.value = new Set()
  deleteTargets.value = []
}

function formatAppsPreview(tagId: string): string {
  const attached = tagApps(tagId)
  const count = t.value.itemCount(attached.length)
  if (!attached.length) return count
  const names = attached.map((app) => app.name || app.bundleId)
  const head = names.slice(0, maxAppsPreview).join(', ')
  return names.length > maxAppsPreview
    ? `${count}: ${head} ${t.value.storePreviewMore(names.length - maxAppsPreview)}`
    : `${count}: ${head}`
}

function formatAliasesPreview(aliases: string[] | undefined): string {
  if (!aliases?.length) return t.value.noValue
  const head = aliases.slice(0, maxAliasesPreview).join(', ')
  return aliases.length > maxAliasesPreview
    ? `${head} ${t.value.storePreviewMore(aliases.length - maxAliasesPreview)}`
    : head
}
</script>

<template>
  <section class="panel store-tags-panel">
    <DataTable
      :columns="columns"
      :sort="sort"
      :direction="direction"
      :selection="{
        checked: allFilteredSelected,
        partial: someFilteredSelected,
        disabled: busy || !filtered.length,
      }"
      :pagination="{
        size: limit,
        total: filtered.length,
        previous: pageIndex > 0,
        next: pageIndex + 1 < pageCount,
        disabled: busy,
      }"
      :empty="!filtered.length"
      :empty-text="query.trim() ? t.emptySearch : t.storeTagsEmpty"
      @sort="changeSort"
      @toggle-all="toggleAll"
      @page-size="changePageSize"
      @navigate="navigate"
    >
      <template #toolbar>
        <TableToolbar
          v-model:query="query"
          :search-label="t.storeTagsSearch"
          menu
          mobile-menu
          @menu="menu = true"
        >
          <button
            type="button"
            class="primary"
            :disabled="busy"
            :aria-label="t.storeCreateTagButton"
            :title="t.storeCreateTagButton"
            @click="openCreate"
          >
            <Icon name="plus" :size="18" />
            <span>{{ t.storeCreateTagButton }}</span>
          </button>
          <button
            type="button"
            class="desktop-only"
            :disabled="busy || selected.size !== 1"
            :aria-label="t.storeEditTag"
            :title="t.storeEditTag"
            @click="editSelected"
          >
            <Icon name="edit" :size="18" />
            <span>{{ t.storeEditTag }}</span>
          </button>
          <button
            type="button"
            class="danger"
            :disabled="busy || !selected.size"
            :aria-label="t.storeDeleteTag"
            :title="t.storeDeleteTag"
            @click="askDeleteSelected"
          >
            <Icon name="trash" :size="18" />
            <span>{{ t.storeDeleteTag }}</span>
            <span v-if="selected.size">({{ t.itemCount(selected.size) }})</span>
          </button>
        </TableToolbar>
      </template>

      <TableRow
        v-for="tag in pageRows"
        :key="tag.id"
        selection
        selectable
        activatable
        :selected="selected.has(tag.id)"
        :disabled="busy"
        :label="tag.name"
        @toggle="toggle(tag.id)"
        @activate="openEdit(tag.id)"
      >
        <td class="app-cell tag-col-name">
          <div>
            <span class="badge store-tag-badge" :class="tagColorClass(tag.color)">
              {{ tag.name }}
            </span>
            <span class="mobile-only app-meta">
              {{ t.storeColTagWeight }}: {{ tag.weight ?? 0 }} · {{ formatAppsPreview(tag.id) }}
            </span>
            <span v-if="tag.aliases?.length" class="mobile-only app-meta">
              {{ formatAliasesPreview(tag.aliases) }}
            </span>
          </div>
        </td>
        <td class="detail-cell tabular tag-col-weight">{{ tag.weight ?? 0 }}</td>
        <td class="detail-cell tag-col-apps">{{ formatAppsPreview(tag.id) }}</td>
        <td class="detail-cell tag-col-aliases">{{ formatAliasesPreview(tag.aliases) }}</td>
      </TableRow>
    </DataTable>

    <Modal v-if="menu" :title="t.more" @close="menu = false">
      <ListMenu
        :columns="columns"
        :sort="sort"
        :direction="direction"
        error=""
        :busy="busy"
        :searching="!!query.trim()"
        :rows="filtered.length"
        :selected="selected.size"
        @sort="changeSort"
        @select-all="selectAll"
        @clear="clearSelection"
      >
        <MenuButton
          icon="edit"
          class="mobile-only"
          :disabled="busy || selected.size !== 1"
          @click="editSelected"
        >
          {{ t.storeEditTag }}
        </MenuButton>
      </ListMenu>
    </Modal>

    <StoreTagEditDialog
      v-if="editorOpen"
      :owner="owner"
      :repo="repo"
      :tag="editingTag"
      :apps="apps"
      :attached-apps="editingTag ? tagApps(editingTag.id) : []"
      :busy="busy"
      :save-tag="saveTag"
      :delete-tag="deleteTag"
      @close="editorOpen = false"
    />

    <ConfirmDialog
      v-if="deleteTargets.length"
      :title="t.storeDeleteTagsConfirmTitle(deleteTargets.length)"
      :action="t.storeDeleteTag"
      tone="danger"
      icon="trash"
      :busy="busy"
      @close="deleteTargets = []"
      @confirm="confirmDelete"
    >
      <p>{{ t.storeDeleteTagsConfirmText }}</p>
      <p v-for="id in deleteTargets" :key="id">
        <strong>{{ tagNameById.get(id) ?? id }}</strong>
      </p>
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.store-tags-panel {
  padding: var(--s4);
}
.store-tags-panel :deep(th.tag-col-name) {
  width: 26%;
}
.store-tags-panel :deep(th.tag-col-weight) {
  width: 12%;
}
.store-tags-panel :deep(th.tag-col-apps) {
  width: 32%;
}
.store-tags-panel :deep(th.tag-col-aliases) {
  width: 24%;
}
.tabular {
  font-variant-numeric: tabular-nums;
}
@media (max-width: 600px) {
  .tag-col-weight,
  .tag-col-apps,
  .tag-col-aliases {
    display: none;
  }
}
</style>
