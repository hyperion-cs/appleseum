<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { PageDirection } from '../api/pagination.ts'
import { storeIconUrl } from '../api/storeAdmin.ts'
import { tagColorClass } from '../api/tagColors.ts'
import type { App, StoreAppUpdateRequest, StoreOverview, Tag } from '../api/types.ts'
import { usePageSizing } from '../composables/usePageSizing.ts'
import { purchaseDate } from '../i18n/format.ts'
import { t } from '../i18n/index.ts'
import DataTable from '../components/DataTable.vue'
import Icon from '../components/Icon.vue'
import ListMenu from '../components/ListMenu.vue'
import MenuButton from '../components/MenuButton.vue'
import Modal from '../components/Modal.vue'
import TableRow from '../components/TableRow.vue'
import TableToolbar from '../components/TableToolbar.vue'
import type { TableColumn } from '../components/table.ts'
import StoreAppVersionsDialog from './StoreAppVersionsDialog.vue'
import StoreTagPickerDialog from './StoreTagPickerDialog.vue'

const props = defineProps<{
  owner: string
  repo: string
  apps: App[]
  tags: Tag[]
  tagById: Map<string, Tag>
  appsByTagId: Map<string, App[]>
  draftPathSet: Set<string>
  syncedAt: string
  hasToken: boolean
  busy: boolean
  removeVersion: (bundleId: string, cdHash: string) => Promise<StoreOverview | null>
  updateApp: (bundleId: string, req: StoreAppUpdateRequest) => Promise<StoreOverview | null>
}>()
defineEmits<{ addIpa: [] }>()

const query = ref('')
const sort = ref('name')
const direction = ref<'asc' | 'desc'>('asc')
const pageIndex = ref(0)
const selected = ref(new Set<string>())
const menu = ref(false)
const versionsBundleId = ref('')
const tagPickerBundleId = ref('')
const { limit, choosePageSize } = usePageSizing(() => 'storeApps')

const columns = computed<TableColumn[]>(() => [
  { key: 'name', label: t.value.storeColApp, class: 'apps-col-app' },
  { key: 'tags', label: t.value.storeColTags, class: 'apps-col-tags' },
  { key: 'versions', label: t.value.storeColVersion, class: 'apps-col-versions' },
  { key: 'status', label: t.value.storeColStatus, class: 'apps-col-status' },
])

function hasDraftVersion(app: App) {
  return app.versions.some((ver) => props.draftPathSet.has(ver.file.path))
}

function appTags(app: App): Tag[] {
  const out: Tag[] = []
  for (const tid of app.tags ?? []) {
    const tag = props.tagById.get(tid)
    if (tag) out.push(tag)
  }
  return out
}

function appTagsSortKey(app: App): string {
  return appTags(app)
    .map((tag) => tag.name)
    .join(', ')
}

function appTagsAriaLabel(app: App): string {
  const list = appTags(app)
  return `${t.value.storeColTags}: ${list.length ? list.map((tag) => tag.name).join(', ') : t.value.storeTagEmptyCell}`
}

function latestVersionLabel(app: App) {
  const latest = app.versions[0]
  if (!latest) return t.value.noValue
  return latest.build && latest.build !== latest.version
    ? `${latest.version} (${latest.build})`
    : latest.version
}

function latestReleasedAt(app: App): string {
  return app.versions[0]?.releasedAt ?? ''
}

function canPickTags(app: App): boolean {
  return props.tags.length > 0 || (app.tags?.length ?? 0) > 0
}

const versionsApp = computed(() =>
  versionsBundleId.value
    ? (props.apps.find((app) => app.bundleId === versionsBundleId.value) ?? null)
    : null,
)
const tagPickerApp = computed(() =>
  tagPickerBundleId.value
    ? (props.apps.find((app) => app.bundleId === tagPickerBundleId.value) ?? null)
    : null,
)

const filtered = computed(() => {
  const needle = query.value.trim().toLowerCase()
  if (!needle) return props.apps
  return props.apps.filter((app) => {
    const attached = appTags(app)
    const released = latestReleasedAt(app)
    return [
      app.name,
      app.bundleId,
      app.artistName,
      app.appId ? String(app.appId) : '',
      released ? purchaseDate(released) : '',
      ...(app.aliases ?? []),
      ...attached.flatMap((tag) => [tag.name, ...(tag.aliases ?? [])]),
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
    if (sort.value === 'tags') cmp = appTagsSortKey(a).localeCompare(appTagsSortKey(b))
    else if (sort.value === 'versions') cmp = a.versions.length - b.versions.length
    else if (sort.value === 'status') cmp = Number(hasDraftVersion(b)) - Number(hasDraftVersion(a))
    else cmp = a.name.localeCompare(b.name)
    return (cmp || a.bundleId.localeCompare(b.bundleId)) * dir
  })
})

const pageCount = computed(() => Math.max(1, Math.ceil(sorted.value.length / limit.value)))
const pageRows = computed(() => {
  const start = pageIndex.value * limit.value
  return sorted.value.slice(start, start + limit.value)
})

const allFilteredSelected = computed(
  () =>
    filtered.value.length > 0 && filtered.value.every((app) => selected.value.has(app.bundleId)),
)
const someFilteredSelected = computed(() => selected.value.size > 0 && !allFilteredSelected.value)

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
    if (versionsBundleId.value && !valid.has(versionsBundleId.value)) versionsBundleId.value = ''
    if (tagPickerBundleId.value && !valid.has(tagPickerBundleId.value)) tagPickerBundleId.value = ''
  },
)

function changeSort(key: string) {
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

function selectAll() {
  selected.value = new Set(filtered.value.map((app) => app.bundleId))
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

function openVersions(bundleId: string) {
  menu.value = false
  versionsBundleId.value = bundleId
}

function openSelectedVersions() {
  if (selected.value.size !== 1) return
  const [bundleId] = [...selected.value]
  if (bundleId) openVersions(bundleId)
}

function openTagPicker(bundleId: string) {
  menu.value = false
  tagPickerBundleId.value = bundleId
}

async function applyTags(nextTagIds: string[]) {
  const app = tagPickerApp.value
  tagPickerBundleId.value = ''
  if (!app || props.busy) return
  const current = app.tags ?? []
  if (
    current.length === nextTagIds.length &&
    current.every((id, index) => id === nextTagIds[index])
  ) {
    return
  }
  await props.updateApp(app.bundleId, {
    name: '',
    tags: nextTagIds,
    aliases: app.aliases ?? [],
  })
}
</script>

<template>
  <section class="panel store-apps-panel">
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
      :empty-text="
        query.trim()
          ? t.emptySearch
          : syncedAt
            ? t.storeEmptyApps
            : `${t.storeEmptyApps} ${hasToken ? t.storeSyncHint : t.storeNeedTokenHint}`
      "
      @sort="changeSort"
      @toggle-all="toggleAll"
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
            class="primary"
            :disabled="busy"
            :aria-label="t.storeAddIpaButton"
            :title="t.storeAddIpaButton"
            @click="$emit('addIpa')"
          >
            <Icon name="plus" :size="18" />
            <span>{{ t.storeAddIpaButton }}</span>
          </button>
          <button
            type="button"
            class="desktop-only"
            :disabled="busy || selected.size !== 1"
            :aria-label="t.details"
            :title="t.details"
            @click="openSelectedVersions"
          >
            <Icon name="eye" :size="18" />
            <span>{{ t.details }}</span>
          </button>
        </TableToolbar>
      </template>

      <TableRow
        v-for="app in pageRows"
        :key="app.bundleId"
        selection
        selectable
        activatable
        :selected="selected.has(app.bundleId)"
        :disabled="busy"
        :label="app.name"
        @toggle="toggle(app.bundleId)"
        @activate="openVersions(app.bundleId)"
      >
        <td class="app-cell apps-col-app">
          <div class="app-summary">
            <img
              v-if="app.icon"
              :src="storeIconUrl(owner, repo, app.icon)"
              alt=""
              width="40"
              height="40"
              class="app-icon-md"
            />
            <div v-else class="app-icon-placeholder">
              <Icon name="app" :size="20" />
            </div>
            <div class="apps-title-stack">
              <strong>{{ app.name }}</strong>
              <span class="app-meta mono">{{ app.bundleId }}</span>
              <span class="mobile-only app-meta">
                {{ latestVersionLabel(app) }}
                <template v-if="app.versions.length > 1">
                  ({{ t.storeMoreVersions(app.versions.length - 1) }})
                </template>
                <template v-if="latestReleasedAt(app)">
                  , {{ purchaseDate(latestReleasedAt(app)) }}
                </template>
                , {{ hasDraftVersion(app) ? t.storeBadgeDraft : t.storeBadgePublished }}
              </span>
              <div class="mobile-only apps-mobile-badges">
                <button
                  type="button"
                  class="apps-tags-button"
                  :disabled="busy || !canPickTags(app)"
                  :aria-label="appTagsAriaLabel(app)"
                  @click.stop="openTagPicker(app.bundleId)"
                >
                  <span v-if="appTags(app).length" class="store-tag-list">
                    <span
                      v-for="tag in appTags(app)"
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
          </div>
        </td>
        <td class="detail-cell apps-col-tags">
          <button
            type="button"
            class="apps-tags-button"
            :disabled="busy || !canPickTags(app)"
            :aria-label="appTagsAriaLabel(app)"
            @click.stop="openTagPicker(app.bundleId)"
          >
            <span v-if="appTags(app).length" class="store-tag-list">
              <span
                v-for="tag in appTags(app)"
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
        <td class="detail-cell apps-col-versions">
          <div class="version-stack">
            <div class="versions-cell">
              <span>{{ latestVersionLabel(app) }}</span>
              <span v-if="app.versions.length > 1" class="badge">
                {{ t.storeMoreVersions(app.versions.length - 1) }}
              </span>
            </div>
            <span v-if="latestReleasedAt(app)" class="app-meta">
              {{ purchaseDate(latestReleasedAt(app)) }}
            </span>
          </div>
        </td>
        <td class="detail-cell apps-col-status">
          <span class="badge" :class="hasDraftVersion(app) ? 'warning' : ''">
            {{ hasDraftVersion(app) ? t.storeBadgeDraft : t.storeBadgePublished }}
          </span>
        </td>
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
          icon="eye"
          class="mobile-only"
          :disabled="busy || selected.size !== 1"
          @click="openSelectedVersions"
        >
          {{ t.details }}
        </MenuButton>
      </ListMenu>
    </Modal>

    <StoreAppVersionsDialog
      v-if="versionsApp"
      :owner="owner"
      :repo="repo"
      :app="versionsApp"
      :tags="appTags(versionsApp)"
      :can-pick-tags="canPickTags(versionsApp)"
      :draft-path-set="draftPathSet"
      :busy="busy"
      :remove-version="removeVersion"
      :update-app="updateApp"
      @close="versionsBundleId = ''"
      @pick-tags="versionsApp && openTagPicker(versionsApp.bundleId)"
    />

    <StoreTagPickerDialog
      v-if="tagPickerApp"
      :tags="tags"
      :selected-ids="tagPickerApp.tags ?? []"
      :apps-by-tag-id="appsByTagId"
      @close="tagPickerBundleId = ''"
      @confirm="applyTags"
    />
  </section>
</template>

<style scoped>
.store-apps-panel {
  padding: var(--s4);
}
.store-apps-panel :deep(th.apps-col-app) {
  width: 38%;
}
.store-apps-panel :deep(th.apps-col-tags) {
  width: 24%;
}
.store-apps-panel :deep(th.apps-col-versions) {
  width: 18%;
}
.store-apps-panel :deep(th.apps-col-status) {
  width: 14%;
}
.app-icon-md,
.app-icon-placeholder {
  width: 40px;
  height: 40px;
  border-radius: var(--r2);
  flex-shrink: 0;
}
.app-icon-md {
  object-fit: cover;
}
.app-icon-placeholder {
  background: var(--soft);
  color: var(--muted);
  display: grid;
  place-items: center;
}
.apps-title-stack {
  display: flex;
  flex-direction: column;
  min-width: 0;
  gap: 2px;
}
.versions-cell {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--s2);
}
.version-stack {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.apps-tags-button {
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
.apps-tags-button:not(:disabled) {
  cursor: pointer;
}
.apps-tags-button:not(:disabled):hover {
  border-color: var(--accent);
}
.mono {
  font-family: ui-monospace, monospace;
}
@media (max-width: 600px) {
  .apps-col-tags,
  .apps-col-versions,
  .apps-col-status {
    display: none;
  }
  .mobile-only.apps-mobile-badges {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--s1);
    margin-top: var(--s1);
  }
}
</style>
