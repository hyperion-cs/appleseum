<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'
import { storeIconUrl } from '../api/storeAdmin.ts'
import { normalizeTagColor, storeTagColors, tagColorClass } from '../api/tagColors.ts'
import type { App, StoreOverview, StoreTagSaveRequest, Tag, TagColor } from '../api/types.ts'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import Icon from '../components/Icon.vue'
import Modal from '../components/Modal.vue'
import { t } from '../i18n/index.ts'
import StoreAppPickerDialog from './StoreAppPickerDialog.vue'

const props = defineProps<{
  owner: string
  repo: string
  tag: Tag | null
  apps: App[]
  attachedApps: App[]
  busy: boolean
  saveTag: (req: StoreTagSaveRequest) => Promise<StoreOverview | null>
  deleteTag: (tagId: string) => Promise<StoreOverview | null>
}>()
const emit = defineEmits<{ close: [] }>()

const formId = useId()
const newName = ref('')
const editName = ref('')
const newWeight = ref('0')
const editWeight = ref('0')
const selectedColor = ref<TagColor>('blue')
const newAliases = ref('')
const draftApps = ref<string[]>([])
const aliasDraft = ref('')
const pickerOpen = ref(false)
const deleteConfirmOpen = ref(false)

const isEdit = computed(() => props.tag !== null)

const appByBundleId = computed(() => {
  const map = new Map<string, App>()
  for (const app of props.apps) map.set(app.bundleId, app)
  return map
})

const currentApps = computed(() =>
  props.tag ? props.attachedApps.map((app) => app.bundleId) : draftApps.value,
)

const pickerCandidates = computed(() => {
  const chosen = new Set(currentApps.value)
  return props.apps.filter((app) => !chosen.has(app.bundleId))
})

function parseWeight(raw: string): number {
  const num = Number(raw)
  return Number.isFinite(num) ? Math.trunc(num) : 0
}

const editWeightChanged = computed(
  () => props.tag !== null && parseWeight(editWeight.value) !== (props.tag.weight ?? 0),
)

watch(
  () => props.tag,
  (next, prev) => {
    if (prev && !next && !deleteConfirmOpen.value) emit('close')
    if (next) {
      if (next.id !== prev?.id || next.name !== prev?.name) {
        editName.value = next.name
      }
      if (next.id !== prev?.id || (next.weight ?? 0) !== (prev?.weight ?? 0)) {
        editWeight.value = String(next.weight ?? 0)
      }
      selectedColor.value = normalizeTagColor(next.color)
    } else if (prev) {
      newWeight.value = '0'
      selectedColor.value = 'blue'
    }
  },
  { immediate: true },
)

function splitAliases(raw: string): string[] {
  return raw
    .split(',')
    .map((item) => item.trim())
    .filter(Boolean)
}

function saveExisting(patch: Partial<StoreTagSaveRequest>) {
  if (!props.tag) return Promise.resolve(null)
  return props.saveTag({
    id: props.tag.id,
    name: patch.name ?? props.tag.name,
    color: patch.color ?? normalizeTagColor(props.tag.color),
    weight: patch.weight ?? props.tag.weight ?? 0,
    aliases: patch.aliases ?? props.tag.aliases ?? [],
    apps: patch.apps ?? currentApps.value,
  })
}

async function saveMainFields() {
  const name = editName.value.trim()
  const weight = parseWeight(editWeight.value)
  if (
    !props.tag ||
    !name ||
    (name === props.tag.name && weight === (props.tag.weight ?? 0)) ||
    props.busy
  ) {
    return
  }
  await saveExisting({ name, weight })
}

async function selectColor(color: TagColor) {
  selectedColor.value = color
  if (!props.tag || normalizeTagColor(props.tag.color) === color || props.busy) return
  await saveExisting({ color })
}

async function onPickedApps(bundleIds: string[]) {
  pickerOpen.value = false
  if (!bundleIds.length) return
  if (props.tag) {
    const nextApps = [...new Set([...currentApps.value, ...bundleIds])]
    await saveExisting({ apps: nextApps })
    return
  }
  const existing = new Set(draftApps.value)
  for (const bid of bundleIds) {
    if (!existing.has(bid)) {
      existing.add(bid)
      draftApps.value.push(bid)
    }
  }
}

async function removeMember(bundleId: string) {
  if (props.busy) return
  const nextApps = currentApps.value.filter((bid) => bid !== bundleId)
  if (props.tag) {
    await saveExisting({ apps: nextApps })
  } else {
    draftApps.value = nextApps
  }
}

async function addAlias() {
  const alias = aliasDraft.value.trim()
  if (!props.tag || !alias || props.busy) return
  const existing = props.tag.aliases ?? []
  if (existing.includes(alias)) {
    aliasDraft.value = ''
    return
  }
  if (await saveExisting({ aliases: [...existing, alias] })) {
    aliasDraft.value = ''
  }
}

async function removeAlias(alias: string) {
  if (!props.tag || props.busy) return
  const nextAliases = (props.tag.aliases ?? []).filter((item) => item !== alias)
  await saveExisting({ aliases: nextAliases })
}

async function createTag() {
  const name = newName.value.trim()
  if (!name || props.busy) return
  if (
    await props.saveTag({
      id: '',
      name,
      color: selectedColor.value,
      weight: parseWeight(newWeight.value),
      aliases: splitAliases(newAliases.value),
      apps: [...draftApps.value],
    })
  ) {
    emit('close')
  }
}

async function confirmDeleteTag() {
  if (!props.tag || props.busy) return
  if (await props.deleteTag(props.tag.id)) {
    deleteConfirmOpen.value = false
    emit('close')
  }
}
</script>

<template>
  <Modal
    :title="tag ? t.storeEditTagTitle(tag.name) : t.storeCreateTagTitle"
    wide
    :dismissible="!busy"
    @close="$emit('close')"
  >
    <div class="tag-dialog">
      <template v-if="isEdit && tag">
        <div class="tag-edit-header">
          <div class="tag-edit-summary">
            <span class="badge store-tag-badge" :class="tagColorClass(tag.color)">
              {{ tag.name }}
            </span>
            <span class="muted">
              {{ t.storeTagMembersTitle }}: {{ t.itemCount(currentApps.length) }}
            </span>
          </div>
          <button type="button" class="danger" :disabled="busy" @click="deleteConfirmOpen = true">
            <Icon name="trash" :size="18" />
            {{ t.storeDeleteTag }}
          </button>
        </div>

        <div class="tag-edit-grid">
          <div class="field-col">
            <label :for="formId + '-edit-name'">{{ t.storeTagNameLabel }}</label>
            <input
              :id="formId + '-edit-name'"
              v-model="editName"
              type="text"
              :placeholder="t.storeTagNamePlaceholder"
              :disabled="busy"
              @keydown.enter.prevent="saveMainFields"
            />
          </div>
          <div class="field-col tag-weight-field">
            <label :for="formId + '-edit-weight'">{{ t.storeTagWeightLabel }}</label>
            <input
              :id="formId + '-edit-weight'"
              v-model="editWeight"
              type="number"
              step="1"
              :disabled="busy"
              @keydown.enter.prevent="saveMainFields"
            />
          </div>
          <button
            type="button"
            class="tag-edit-save-button"
            :disabled="
              busy || !editName.trim() || (editName.trim() === tag.name && !editWeightChanged)
            "
            @click="saveMainFields"
          >
            {{ t.storeTagRenameSave }}
          </button>
        </div>
      </template>

      <div v-else class="tag-form-grid">
        <div class="field-col">
          <label :for="formId + '-name'">{{ t.storeTagNameLabel }}</label>
          <input
            :id="formId + '-name'"
            v-model="newName"
            type="text"
            :placeholder="t.storeTagNamePlaceholder"
            :disabled="busy"
          />
        </div>
        <div class="field-col">
          <label :for="formId + '-aliases'">{{ t.storeTagAliasesLabel }}</label>
          <input
            :id="formId + '-aliases'"
            v-model="newAliases"
            type="text"
            :placeholder="t.storeTagAliasesPlaceholder"
            :disabled="busy"
          />
        </div>
        <div class="field-col tag-weight-field">
          <label :for="formId + '-weight'">{{ t.storeTagWeightLabel }}</label>
          <input
            :id="formId + '-weight'"
            v-model="newWeight"
            type="number"
            step="1"
            :disabled="busy"
          />
        </div>
      </div>

      <div class="field-col">
        <span :id="formId + '-color-label'" class="field-label">{{ t.storeTagColorLabel }}</span>
        <div class="color-swatches" role="radiogroup" :aria-labelledby="formId + '-color-label'">
          <button
            v-for="color in storeTagColors"
            :key="color"
            type="button"
            role="radio"
            class="color-swatch"
            :class="[tagColorClass(color), { active: selectedColor === color }]"
            :aria-checked="selectedColor === color"
            :aria-label="t.storeTagColorNames[color]"
            :title="t.storeTagColorNames[color]"
            :disabled="busy"
            @click="selectColor(color)"
          >
            <Icon v-if="selectedColor === color" name="check" :size="16" />
          </button>
        </div>
      </div>

      <section v-if="isEdit && tag" class="sub-block">
        <h4>{{ t.storeTagAliasesSection }}</h4>
        <div v-if="tag.aliases?.length" class="alias-chips">
          <span v-for="alias in tag.aliases" :key="alias" class="alias-chip">
            <span>{{ alias }}</span>
            <button
              type="button"
              class="chip-close"
              :aria-label="t.remove"
              :disabled="busy"
              @click="removeAlias(alias)"
            >
              <Icon name="close" :size="14" />
            </button>
          </span>
        </div>
        <p v-else class="muted">{{ t.storeTagNoAliases }}</p>
        <form class="inline-row" @submit.prevent="addAlias">
          <input
            v-model="aliasDraft"
            type="text"
            :placeholder="t.storeAliasAddPlaceholder"
            :disabled="busy"
          />
          <button type="submit" :disabled="busy || !aliasDraft.trim()">
            <Icon name="plus" :size="18" />
            {{ t.storeAliasAddButton }}
          </button>
        </form>
      </section>

      <section class="sub-block">
        <div class="sub-header">
          <h4>{{ t.storeTagMembersTitle }}</h4>
          <button
            type="button"
            :disabled="busy || !pickerCandidates.length"
            @click="pickerOpen = true"
          >
            <Icon name="plus" :size="18" />
            {{ t.storePickAppsButton }}
          </button>
        </div>

        <p v-if="!currentApps.length" class="muted">{{ t.storeTagNoMembers }}</p>

        <div v-else class="tag-apps" data-scrollbar>
          <div v-for="bid in currentApps" :key="bid" class="tag-app-row">
            <div class="tag-app-info">
              <img
                v-if="appByBundleId.get(bid)?.icon"
                :src="storeIconUrl(owner, repo, appByBundleId.get(bid)!.icon)"
                alt=""
                width="32"
                height="32"
                class="app-icon-sm"
              />
              <div>
                <strong>{{ appByBundleId.get(bid)?.name ?? bid }}</strong>
                <small class="mono">{{ bid }}</small>
              </div>
            </div>
            <button
              type="button"
              class="icon-button danger"
              :aria-label="t.storeRemoveFromTag"
              :title="t.storeRemoveFromTag"
              :disabled="busy"
              @click="removeMember(bid)"
            >
              <Icon name="close" :size="18" />
            </button>
          </div>
        </div>
      </section>

      <div class="modal-actions">
        <button v-if="isEdit" type="button" :disabled="busy" @click="$emit('close')">
          {{ t.close }}
        </button>
        <template v-else>
          <button type="button" :disabled="busy" @click="$emit('close')">
            {{ t.cancel }}
          </button>
          <button
            type="button"
            class="primary"
            :disabled="busy || !newName.trim()"
            @click="createTag"
          >
            <Icon name="plus" :size="18" />
            {{ t.storeCreateTagButton }}
          </button>
        </template>
      </div>
    </div>

    <StoreAppPickerDialog
      v-if="pickerOpen"
      :owner="owner"
      :repo="repo"
      :apps="pickerCandidates"
      :busy="busy"
      @close="pickerOpen = false"
      @confirm="onPickedApps"
    />

    <ConfirmDialog
      v-if="deleteConfirmOpen && tag"
      :title="t.storeDeleteTagConfirmTitle"
      :action="t.storeDeleteTag"
      tone="danger"
      icon="trash"
      :busy="busy"
      @close="deleteConfirmOpen = false"
      @confirm="confirmDeleteTag"
    >
      <p>{{ t.storeDeleteTagConfirmText(tag.name) }}</p>
    </ConfirmDialog>
  </Modal>
</template>

<style scoped>
.tag-dialog {
  display: flex;
  flex-direction: column;
  gap: var(--s4);
}
.tag-edit-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: var(--s3);
  flex-wrap: wrap;
}
.tag-edit-summary {
  display: flex;
  align-items: center;
  gap: var(--s2);
  flex-wrap: wrap;
}
.tag-form-grid {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) 150px;
  gap: var(--s3);
}
.tag-edit-grid {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 150px auto;
  gap: var(--s2) var(--s3);
  align-items: end;
}
.tag-edit-save-button {
  height: var(--control);
}
.field-col {
  display: flex;
  flex-direction: column;
  gap: var(--s1);
}
.field-col label,
.field-label {
  margin: 0;
  font-size: var(--sm);
  font-weight: var(--medium);
}
.field-col input {
  margin-top: 0;
  height: var(--control);
  padding: var(--s2) var(--s3);
  border-radius: var(--r2);
}
.color-swatches {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s2);
}
.color-swatch {
  width: 36px;
  height: 36px;
  min-height: 36px;
  padding: 0;
  border-radius: var(--pill);
  border: 2px solid transparent;
  display: inline-grid;
  place-items: center;
  cursor: pointer;
}
.color-swatch.tag-blue {
  background: var(--tag-blue-bg);
  color: var(--tag-blue);
}
.color-swatch.tag-purple {
  background: var(--tag-purple-bg);
  color: var(--tag-purple);
}
.color-swatch.tag-green {
  background: var(--tag-green-bg);
  color: var(--tag-green);
}
.color-swatch.tag-amber {
  background: var(--tag-amber-bg);
  color: var(--tag-amber);
}
.color-swatch.tag-red {
  background: var(--tag-red-bg);
  color: var(--tag-red);
}
.color-swatch.tag-gray {
  background: var(--tag-gray-bg);
  color: var(--tag-gray);
}
.color-swatch.active {
  border-color: currentColor;
}
.sub-block {
  display: flex;
  flex-direction: column;
  gap: var(--s2);
  border-top: 1px solid var(--subtle-line);
  padding-top: var(--s3);
}
.sub-block h4 {
  margin: 0;
  font-size: var(--sm);
}
.sub-block p {
  margin: 0;
  font-size: var(--sm);
}
.sub-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: var(--s2);
  flex-wrap: wrap;
}
.alias-chips {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s2);
}
.alias-chip {
  display: inline-flex;
  align-items: center;
  gap: var(--s1);
  padding: var(--s1) var(--s2);
  border-radius: var(--pill);
  background: var(--soft);
  font-size: var(--xs);
}
.chip-close {
  min-height: 20px;
  padding: 2px;
  border-color: transparent;
  background: transparent;
}
.inline-row {
  display: flex;
  gap: var(--s2);
  align-items: center;
  margin-top: 0;
}
.inline-row input {
  flex: 1;
  margin-top: 0;
  height: var(--control);
  padding: var(--s2) var(--s3);
  border-radius: var(--r2);
}
.tag-apps {
  display: flex;
  flex-direction: column;
  gap: var(--s2);
  max-height: 280px;
  overflow-y: auto;
}
.tag-app-row {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: var(--s3);
  padding: var(--s2) var(--s3);
  border: 1px solid var(--subtle-line);
  border-radius: var(--r2);
}
.tag-app-info {
  display: flex;
  align-items: center;
  gap: var(--s3);
  min-width: 0;
}
.tag-app-info > div {
  display: flex;
  flex-direction: column;
  min-width: 0;
}
.tag-app-info strong {
  font-size: var(--sm);
}
.mono {
  font-family: ui-monospace, monospace;
  overflow-wrap: anywhere;
}
.app-icon-sm {
  border-radius: var(--r1);
  object-fit: cover;
  flex-shrink: 0;
}
@media (max-width: 600px) {
  .tag-form-grid,
  .tag-edit-grid {
    grid-template-columns: minmax(0, 1fr);
  }
  .inline-row {
    flex-direction: column;
    align-items: stretch;
  }
}
</style>
