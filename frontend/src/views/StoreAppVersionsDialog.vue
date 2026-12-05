<script setup lang="ts">
import { computed, nextTick, ref, useTemplateRef, watch } from 'vue'
import type { PageDirection } from '../api/pagination.ts'
import { storeIconUrl } from '../api/storeAdmin.ts'
import { tagColorClass } from '../api/tagColors.ts'
import type { App, StoreAppUpdateRequest, StoreOverview, Tag, Version } from '../api/types.ts'
import { usePageSizing } from '../composables/usePageSizing.ts'
import { bytes, purchaseDate } from '../i18n/format.ts'
import { t } from '../i18n/index.ts'
import ConfirmDialog from '../components/ConfirmDialog.vue'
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
  app: App
  tags: Tag[]
  canPickTags?: boolean
  draftPathSet: Set<string>
  busy: boolean
  removeVersion: (bundleId: string, cdHash: string) => Promise<StoreOverview | null>
  updateApp: (bundleId: string, req: StoreAppUpdateRequest) => Promise<StoreOverview | null>
}>()
defineEmits<{ close: []; pickTags: [] }>()

const nameInputRef = useTemplateRef<HTMLInputElement>('nameInputRef')
const editingName = ref(false)
const nameDraft = ref('')
const aliasDraft = ref('')

const query = ref('')
const sort = ref('version')
const direction = ref<'asc' | 'desc'>('desc')
const pageIndex = ref(0)
const selected = ref(new Set<string>())
const menu = ref(false)
const deleteTargets = ref<Version[]>([])
const { limit, choosePageSize } = usePageSizing(() => 'storeAppVersions')

watch(
  () => props.app.bundleId,
  () => {
    editingName.value = false
    nameDraft.value = ''
    aliasDraft.value = ''
  },
)

const tagsAriaLabel = computed(
  () =>
    `${t.value.storeColTags}: ${props.tags.length ? props.tags.map((tag) => tag.name).join(', ') : t.value.storeTagEmptyCell}`,
)

async function startEditName() {
  if (props.busy) return
  nameDraft.value = props.app.name
  editingName.value = true
  await nextTick()
  nameInputRef.value?.focus()
  nameInputRef.value?.select()
}

function cancelEditName() {
  editingName.value = false
  nameDraft.value = ''
}

async function saveAppName() {
  const nextName = nameDraft.value.trim()
  if (!nextName || nextName === props.app.name || props.busy) {
    if (nextName === props.app.name) editingName.value = false
    return
  }
  const updated = await props.updateApp(props.app.bundleId, {
    name: nextName,
    tags: props.app.tags ?? [],
    aliases: props.app.aliases ?? [],
  })
  if (updated) editingName.value = false
}

async function addPrivateAlias() {
  const alias = aliasDraft.value.trim()
  if (!alias || props.busy) return
  const existing = props.app.aliases ?? []
  if (existing.includes(alias)) {
    aliasDraft.value = ''
    return
  }
  if (
    await props.updateApp(props.app.bundleId, {
      name: '',
      tags: props.app.tags ?? [],
      aliases: [...existing, alias],
    })
  ) {
    aliasDraft.value = ''
  }
}

async function removePrivateAlias(alias: string) {
  if (props.busy) return
  const nextAliases = (props.app.aliases ?? []).filter((item) => item !== alias)
  await props.updateApp(props.app.bundleId, {
    name: '',
    tags: props.app.tags ?? [],
    aliases: nextAliases,
  })
}

const columns = computed<TableColumn[]>(() => [
  { key: 'version', label: t.value.storeColVersion, class: 'ver-col-version' },
  { key: 'releasedAt', label: t.value.detailsReleased, class: 'ver-col-released' },
  { key: 'minOs', label: t.value.storeColMinOs, class: 'ver-col-os' },
  { key: 'size', label: t.value.storeColSize, class: 'ver-col-size' },
  { key: 'cdHash', label: t.value.storeColBuildHash, class: 'ver-col-hash' },
  { key: 'status', label: t.value.storeColStatus, class: 'ver-col-status' },
])

function isDraft(ver: Version) {
  return props.draftPathSet.has(ver.file.path)
}

const filtered = computed(() => {
  const needle = query.value.trim().toLowerCase()
  if (!needle) return props.app.versions
  return props.app.versions.filter((ver) =>
    [
      ver.version,
      ver.build,
      ver.releasedAt ? purchaseDate(ver.releasedAt) : '',
      ver.minOs,
      ver.cdHash,
      isDraft(ver) ? t.value.storeBadgeDraft : t.value.storeBadgePublished,
    ]
      .join(' ')
      .toLowerCase()
      .includes(needle),
  )
})

const sorted = computed(() => {
  if (sort.value === 'version' && direction.value === 'desc') return filtered.value
  if (sort.value === 'version' && direction.value === 'asc') return [...filtered.value].reverse()
  const dir = direction.value === 'asc' ? 1 : -1
  return [...filtered.value].sort((a, b) => {
    let cmp = 0
    if (sort.value === 'size') cmp = a.file.size - b.file.size
    else if (sort.value === 'releasedAt')
      cmp = (a.releasedAt || '').localeCompare(b.releasedAt || '')
    else if (sort.value === 'minOs')
      cmp = (a.minOs || '').localeCompare(b.minOs || '', undefined, { numeric: true })
    else if (sort.value === 'cdHash') cmp = a.cdHash.localeCompare(b.cdHash)
    else if (sort.value === 'status') cmp = Number(isDraft(b)) - Number(isDraft(a))
    return (cmp || a.cdHash.localeCompare(b.cdHash)) * dir
  })
})

const pageCount = computed(() => Math.max(1, Math.ceil(sorted.value.length / limit.value)))
const pageRows = computed(() => {
  const start = pageIndex.value * limit.value
  return sorted.value.slice(start, start + limit.value)
})

const allFilteredSelected = computed(
  () => filtered.value.length > 0 && filtered.value.every((v) => selected.value.has(v.cdHash)),
)
const someFilteredSelected = computed(
  () => filtered.value.some((v) => selected.value.has(v.cdHash)) && !allFilteredSelected.value,
)

const draftDeleteCount = computed(() => deleteTargets.value.filter((ver) => isDraft(ver)).length)
const publishedDeleteCount = computed(() => deleteTargets.value.length - draftDeleteCount.value)

watch(pageCount, () => {
  if (pageIndex.value >= pageCount.value) pageIndex.value = pageCount.value - 1
})

watch(query, () => {
  pageIndex.value = 0
})

watch(
  () => props.app.versions,
  (list) => {
    const valid = new Set(list.map((v) => v.cdHash))
    const next = new Set([...selected.value].filter((hash) => valid.has(hash)))
    if (next.size !== selected.value.size) selected.value = next
  },
)

function changeSort(key: string) {
  direction.value = sort.value === key && direction.value === 'asc' ? 'desc' : 'asc'
  sort.value = key
  pageIndex.value = 0
}

function toggle(cdHash: string) {
  if (props.busy) return
  const next = new Set(selected.value)
  if (next.has(cdHash)) next.delete(cdHash)
  else next.add(cdHash)
  selected.value = next
}

function selectAll() {
  selected.value = new Set(filtered.value.map((v) => v.cdHash))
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

function askDeleteSelected() {
  if (!selected.value.size) return
  menu.value = false
  deleteTargets.value = props.app.versions.filter((ver) => selected.value.has(ver.cdHash))
}

async function confirmDelete() {
  if (!deleteTargets.value.length || props.busy) return
  const bundleId = props.app.bundleId
  const targets = [...deleteTargets.value]
  for (const ver of targets) {
    const next = await props.removeVersion(bundleId, ver.cdHash)
    if (!next) return
    deleteTargets.value = deleteTargets.value.filter((item) => item.cdHash !== ver.cdHash)
  }
  selected.value = new Set()
  deleteTargets.value = []
}
</script>

<template>
  <Modal :title="t.storeVersionsTitle(app.name)" wide :dismissible="!busy" @close="$emit('close')">
    <div class="versions-dialog">
      <div class="versions-app-head">
        <img
          v-if="app.icon"
          :src="storeIconUrl(owner, repo, app.icon)"
          alt=""
          width="44"
          height="44"
          class="app-icon-md"
        />
        <div v-else class="app-icon-placeholder">
          <Icon name="app" :size="22" />
        </div>
        <div class="versions-app-meta">
          <div class="versions-app-title">
            <form v-if="editingName" class="name-edit-form" @submit.prevent="saveAppName">
              <input
                ref="nameInputRef"
                v-model="nameDraft"
                type="text"
                :placeholder="t.storeAppNamePlaceholder"
                :aria-label="t.storeAppNamePlaceholder"
                :disabled="busy"
                @keydown.esc.prevent="cancelEditName"
              />
              <button
                type="submit"
                class="icon-button"
                :disabled="busy || !nameDraft.trim() || nameDraft.trim() === app.name"
                :aria-label="t.storeTagRenameSave"
                :title="t.storeTagRenameSave"
              >
                <Icon name="check" :size="16" />
              </button>
              <button
                type="button"
                class="icon-button"
                :disabled="busy"
                :aria-label="t.cancel"
                :title="t.cancel"
                @click="cancelEditName"
              >
                <Icon name="close" :size="16" />
              </button>
            </form>
            <template v-else>
              <strong>{{ app.name }}</strong>
              <button
                type="button"
                class="icon-button versions-name-edit-button"
                :disabled="busy"
                :aria-label="t.storeEditAppName"
                :title="t.storeEditAppName"
                @click="startEditName"
              >
                <Icon name="edit" :size="16" />
              </button>
            </template>
            <button
              type="button"
              class="versions-tags-button"
              :disabled="busy || !canPickTags"
              :aria-label="tagsAriaLabel"
              @click="$emit('pickTags')"
            >
              <span v-if="tags.length" class="store-tag-list">
                <span
                  v-for="tag in tags"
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
          <div class="versions-app-sub">
            <code class="mono">{{ app.bundleId }}</code>
            <span v-if="app.appId">App ID {{ app.appId }}</span>
            <span v-if="app.artistName">{{ app.artistName }}</span>
          </div>
        </div>
      </div>

      <section class="app-aliases-card">
        <div class="app-aliases-head">
          <h4>{{ t.storeAppPrivateAliasesSection }}</h4>
        </div>
        <div v-if="app.aliases?.length" class="alias-chips">
          <span v-for="alias in app.aliases" :key="alias" class="alias-chip">
            <span>{{ alias }}</span>
            <button
              type="button"
              class="chip-close"
              :aria-label="t.remove"
              :disabled="busy"
              @click="removePrivateAlias(alias)"
            >
              <Icon name="close" :size="14" />
            </button>
          </span>
        </div>
        <p v-else class="muted app-aliases-empty">{{ t.storeAppNoPrivateAliases }}</p>
        <form class="inline-alias-row" @submit.prevent="addPrivateAlias">
          <input
            v-model="aliasDraft"
            type="text"
            :placeholder="t.storeAppAliasAddPlaceholder"
            :aria-label="t.storeAppAliasAddPlaceholder"
            :disabled="busy"
          />
          <button type="submit" :disabled="busy || !aliasDraft.trim()">
            <Icon name="plus" :size="16" />
            {{ t.storeAppAliasAddButton }}
          </button>
        </form>
      </section>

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
        :empty-text="t.emptySearch"
        @sort="changeSort"
        @toggle-all="toggleAll"
        @page-size="changePageSize"
        @navigate="navigate"
      >
        <template #toolbar>
          <TableToolbar
            v-model:query="query"
            :search-label="t.storeVersionsSearch"
            menu
            mobile-menu
            @menu="menu = true"
          >
            <button
              type="button"
              class="danger"
              :disabled="busy || !selected.size"
              :aria-label="t.storeRemoveVersion"
              :title="t.storeRemoveVersion"
              @click="askDeleteSelected"
            >
              <Icon name="trash" :size="18" />
              <span>{{ t.storeRemoveVersion }}</span>
              <span v-if="selected.size">({{ t.itemCount(selected.size) }})</span>
            </button>
          </TableToolbar>
        </template>

        <TableRow
          v-for="ver in pageRows"
          :key="ver.cdHash"
          selection
          selectable
          :selected="selected.has(ver.cdHash)"
          :disabled="busy"
          :label="ver.version"
          @toggle="toggle(ver.cdHash)"
        >
          <td class="app-cell ver-col-version">
            <div>
              <strong>
                {{ ver.version }}
                <template v-if="ver.build && ver.build !== ver.version">({{ ver.build }})</template>
              </strong>
              <span class="mobile-only app-meta">
                <template v-if="ver.releasedAt">{{ purchaseDate(ver.releasedAt) }},</template>
                <template v-if="ver.minOs">{{ t.storeMinOs(ver.minOs) }},</template>
                {{ bytes(ver.file.size) }}, {{ ver.cdHash.slice(0, 7) }},
                {{ isDraft(ver) ? t.storeBadgeDraft : t.storeBadgePublished }}
              </span>
            </div>
          </td>
          <td class="detail-cell ver-col-released">
            {{ ver.releasedAt ? purchaseDate(ver.releasedAt) : t.noValue }}
          </td>
          <td class="detail-cell ver-col-os">
            {{ ver.minOs ? t.storeMinOs(ver.minOs) : t.noValue }}
          </td>
          <td class="detail-cell ver-col-size">{{ bytes(ver.file.size) }}</td>
          <td class="detail-cell ver-col-hash">
            <code class="mono" :title="`${t.storeBuildHash}: ${ver.cdHash}`">
              {{ ver.cdHash.slice(0, 7) }}
            </code>
          </td>
          <td class="detail-cell ver-col-status">
            <span class="badge" :class="isDraft(ver) ? 'warning' : ''">
              {{ isDraft(ver) ? t.storeBadgeDraft : t.storeBadgePublished }}
            </span>
          </td>
        </TableRow>
      </DataTable>

      <div class="modal-actions">
        <button type="button" :disabled="busy" @click="$emit('close')">
          {{ t.close }}
        </button>
      </div>
    </div>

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
      />
    </Modal>

    <ConfirmDialog
      v-if="deleteTargets.length"
      :title="t.storeRemoveVersionsConfirmTitle(deleteTargets.length)"
      :action="t.storeRemoveVersion"
      tone="danger"
      icon="trash"
      :busy="busy"
      @close="deleteTargets = []"
      @confirm="confirmDelete"
    >
      <p>{{ t.storeRemoveVersionsConfirmText(draftDeleteCount, publishedDeleteCount) }}</p>
      <p v-for="ver in deleteTargets" :key="ver.cdHash" class="mono">
        {{ ver.version }}
        <template v-if="ver.build && ver.build !== ver.version">({{ ver.build }})</template>
        —
        {{ ver.cdHash.slice(0, 7) }}
      </p>
    </ConfirmDialog>
  </Modal>
</template>

<style scoped>
.versions-dialog {
  display: flex;
  flex-direction: column;
  gap: var(--s3);
}
.versions-app-head {
  display: flex;
  align-items: center;
  gap: var(--s3);
  padding: var(--s3);
  border: 1px solid var(--subtle-line);
  border-radius: var(--r2);
  background: var(--soft);
}
.app-icon-md,
.app-icon-placeholder {
  width: 44px;
  height: 44px;
  border-radius: var(--r2);
  flex-shrink: 0;
}
.app-icon-md {
  object-fit: cover;
}
.app-icon-placeholder {
  background: var(--surface);
  color: var(--muted);
  display: grid;
  place-items: center;
}
.versions-app-meta {
  min-width: 0;
  flex: 1;
  display: flex;
  flex-direction: column;
  gap: var(--s1);
}
.versions-app-title {
  display: flex;
  align-items: center;
  gap: var(--s2);
  flex-wrap: wrap;
}
.versions-name-edit-button {
  min-height: 28px;
  min-width: 28px;
  padding: 4px;
}
.name-edit-form {
  display: inline-flex;
  align-items: center;
  gap: var(--s1);
  flex: 1 1 220px;
  margin-top: 0;
}
.name-edit-form input {
  flex: 1;
  min-width: 140px;
  height: 32px;
  margin-top: 0;
  padding: var(--s1) var(--s2);
  border-radius: var(--r1);
}
.versions-tags-button {
  min-height: 28px;
  padding: 2px var(--s1);
  border: 1px solid transparent;
  border-radius: var(--r1);
  background: transparent;
  display: inline-flex;
  align-items: center;
}
.versions-tags-button:not(:disabled) {
  cursor: pointer;
}
.versions-tags-button:not(:disabled):hover {
  border-color: var(--accent);
}
.app-aliases-card {
  display: flex;
  flex-direction: column;
  gap: var(--s2);
  padding: var(--s3);
  border: 1px solid var(--subtle-line);
  border-radius: var(--r2);
  background: var(--soft);
}
.app-aliases-head h4 {
  margin: 0;
  font-size: var(--sm);
  font-weight: var(--medium);
}
.app-aliases-empty {
  margin: 0;
  font-size: var(--xs);
}
.alias-chips {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s1) var(--s2);
}
.alias-chip {
  display: inline-flex;
  align-items: center;
  gap: var(--s1);
  padding: var(--s1) var(--s2);
  border-radius: var(--pill);
  background: var(--surface);
  border: 1px solid var(--subtle-line);
  font-size: var(--xs);
}
.chip-close {
  min-height: 20px;
  padding: 2px;
  border-color: transparent;
  background: transparent;
}
.inline-alias-row {
  display: flex;
  gap: var(--s2);
  align-items: center;
  margin-top: 0;
}
.inline-alias-row input {
  flex: 1;
  min-width: 0;
  height: var(--control);
  margin-top: 0;
  padding: var(--s2) var(--s3);
  border-radius: var(--r2);
}
.versions-app-sub {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s2);
  color: var(--muted);
  font-size: var(--xs);
}
.versions-dialog :deep(th.ver-col-version) {
  width: 24%;
}
.versions-dialog :deep(th.ver-col-released) {
  width: 16%;
}
.versions-dialog :deep(th.ver-col-os) {
  width: 12%;
}
.versions-dialog :deep(th.ver-col-size) {
  width: 14%;
}
.versions-dialog :deep(th.ver-col-hash) {
  width: 14%;
}
.versions-dialog :deep(th.ver-col-status) {
  width: 16%;
}
.mono {
  font-family: ui-monospace, monospace;
}
@media (max-width: 600px) {
  .inline-alias-row {
    flex-direction: column;
    align-items: stretch;
  }
  .ver-col-released,
  .ver-col-os,
  .ver-col-size,
  .ver-col-hash,
  .ver-col-status {
    display: none;
  }
}
</style>
