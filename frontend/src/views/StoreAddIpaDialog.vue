<script setup lang="ts">
import { computed, ref, useTemplateRef, watch } from 'vue'
import type { StoreIpaProgress } from '../api/storeAdmin.ts'
import type { App, StoreOverview, Tag } from '../api/types.ts'
import Icon from '../components/Icon.vue'
import Modal from '../components/Modal.vue'
import SegmentedControl from '../components/SegmentedControl.vue'
import { useFileDrop } from '../composables/useFileDrop.ts'
import { useStoreAddBatch } from '../composables/useStoreAddBatch.ts'
import { bytes } from '../i18n/format.ts'
import { errorText, t } from '../i18n/index.ts'
import StoreAddBatchTable from './StoreAddBatchTable.vue'
import StoreAddInspectDialog from './StoreAddInspectDialog.vue'
import StoreAddLibrarySource from './StoreAddLibrarySource.vue'
import StoreTagPickerDialog from './StoreTagPickerDialog.vue'

const props = defineProps<{
  owner: string
  repo: string
  apps: App[]
  tags: Tag[]
  tagById: Map<string, Tag>
  appsByTagId: Map<string, App[]>
  busy: boolean
  onOverview: (next: StoreOverview) => void
}>()
const emit = defineEmits<{ close: [] }>()

const fileInput = useTemplateRef<HTMLInputElement>('fileInput')
const source = ref<'upload' | 'library'>('upload')
const inspectedKey = ref('')
const pickerTargetKey = ref('')

const batch = useStoreAddBatch({
  owner: () => props.owner,
  repo: () => props.repo,
  apps: () => props.apps,
  onOverview: props.onOverview,
})

const controlsLocked = computed(() => props.busy || batch.submitting.value)
const fileDrop = useFileDrop({
  enabled: () => source.value === 'upload',
  ready: () => !controlsLocked.value,
  drop: batch.enqueueFiles,
})

const sourceOptions = computed(() => [
  { value: 'upload' as const, label: t.value.storeSourceUpload, icon: 'upload' },
  { value: 'library' as const, label: t.value.storeSourceLibrary, icon: 'library' },
])

const inspectedItem = computed(() =>
  inspectedKey.value
    ? (batch.items.value.find((item) => item.key === inspectedKey.value) ?? null)
    : null,
)

const inspectedErrors = computed(() => {
  const item = inspectedItem.value
  if (!item) return []
  const list: string[] = []
  if (item.errorCode) list.push(errorText(item.errorCode))
  if (item.batchDuplicateKind === 'cd_hash') list.push(t.value.storeBatchDuplicateCdHash)
  if (item.batchDuplicateKind === 'version' && !item.allowSameVersion) {
    list.push(t.value.storeBatchDuplicateVersion)
  }
  for (const msg of item.checkResult?.errors ?? []) {
    if (!list.includes(msg)) list.push(msg)
  }
  return list
})

const pickerTargetItem = computed(() =>
  pickerTargetKey.value
    ? (batch.items.value.find((item) => item.key === pickerTargetKey.value) ?? null)
    : null,
)

const canSubmit = computed(
  () =>
    !props.busy && !batch.submitting.value && !batch.checking.value && batch.validCount.value > 0,
)

function transferDetails(progress: StoreIpaProgress): string {
  if (!progress.total) return ''
  return `${bytes(progress.sent ?? 0)} / ${bytes(progress.total)}`
}

const activeProgressLabel = computed(() => {
  const active = batch.activeItem.value
  if (!active) return ''
  const prog = active.progress
  let text = t.value.storeCheckLoading
  if (prog) {
    switch (prog.stage) {
      case 'transferring':
        text = t.value.storeProgressTransferring(prog.percent ?? 0, transferDetails(prog))
        break
      case 'checking':
        text = t.value.storeCheckLoading
        break
      case 'syncing':
        text = t.value.storeProgressSyncing
        break
      case 'preparing':
        text = t.value.storeProgressPreparing
        break
      case 'uploading':
        text = t.value.storeProgressUploading(prog.percent ?? 0, transferDetails(prog))
        break
      case 'updating':
      case 'done':
        text = t.value.storeProgressUpdating
        break
    }
  }
  if (batch.submitting.value && batch.submitTotal.value > 1) {
    return t.value.storeBatchProgressFile(
      batch.submitIndex.value || 1,
      batch.submitTotal.value,
      `${active.label} (${text})`,
    )
  }
  return `${active.label}: ${text}`
})

watch(
  () => batch.items.value,
  (list) => {
    const keys = new Set(list.map((item) => item.key))
    if (inspectedKey.value && !keys.has(inspectedKey.value)) inspectedKey.value = ''
    if (pickerTargetKey.value && !keys.has(pickerTargetKey.value)) pickerTargetKey.value = ''
  },
  { deep: false },
)

watch(source, () => {
  fileDrop.reset()
})

function onFilePicked() {
  const input = fileInput.value
  const files = [...(input?.files ?? [])]
  if (input) input.value = ''
  batch.enqueueFiles(files)
}

function onTagsSelected(tagIds: string[]) {
  if (pickerTargetKey.value) batch.setItemTags(pickerTargetKey.value, tagIds)
  pickerTargetKey.value = ''
}

async function submit() {
  if (!canSubmit.value) return
  const res = await batch.submitAll()
  if (
    res.failedCount === 0 &&
    batch.errorCount.value === 0 &&
    batch.pendingCount.value === 0 &&
    res.addedCount > 0
  ) {
    emit('close')
  }
}
</script>

<template>
  <Modal
    :title="`${t.storeAddIpaTitle} — ${owner}/${repo}`"
    :wide="true"
    :dismissible="!busy && !batch.submitting.value"
    @close="$emit('close')"
  >
    <div class="add-ipa-dialog">
      <SegmentedControl
        v-model="source"
        :label="t.storeAddIpaTitle"
        :options="sourceOptions"
        :disabled="controlsLocked"
        full
      />

      <div v-if="source === 'upload'" class="source-pane">
        <input
          ref="fileInput"
          type="file"
          multiple
          hidden
          accept=".ipa,application/octet-stream"
          @change="onFilePicked"
        />
        <div
          class="drop-box"
          :class="{ dragging: fileDrop.dragging.value, compact: batch.items.value.length > 0 }"
          v-on="fileDrop.handlers"
        >
          <Icon name="upload" :size="22" />
          <p class="muted drop-hint">{{ t.storeDropHint }}</p>
          <button type="button" :disabled="controlsLocked" @click="fileInput?.click()">
            <Icon name="import" :size="18" />
            {{ t.storePickFile }}
          </button>
        </div>
      </div>

      <StoreAddLibrarySource
        v-else
        :controls-locked="controlsLocked"
        :has-library-item="batch.hasLibraryItem"
        @toggle="batch.toggleLibraryItem"
      />

      <div v-if="batch.activeItem.value" class="progress-block" role="status">
        <p class="progress-row">
          <span class="spinner"></span>
          <span>{{ activeProgressLabel }}</span>
        </p>
        <div
          v-if="batch.activeItem.value.progress?.percent !== undefined"
          class="progress-bar"
          role="progressbar"
          :aria-label="activeProgressLabel"
          :aria-valuenow="batch.activeItem.value.progress.percent"
          aria-valuemin="0"
          aria-valuemax="100"
        >
          <div
            class="progress-fill"
            :style="{ width: `${batch.activeItem.value.progress.percent}%` }"
          ></div>
        </div>
      </div>

      <StoreAddBatchTable
        v-if="batch.items.value.length"
        :items="batch.items.value"
        :valid-count="batch.validCount.value"
        :pending-count="batch.pendingCount.value"
        :error-count="batch.errorCount.value"
        :tags="tags"
        :tag-by-id="tagById"
        :controls-locked="controlsLocked"
        @remove-items="batch.removeItems"
        @clear-all="batch.clearNonActive"
        @inspect="(key) => (inspectedKey = key)"
        @pick-tags="(key) => (pickerTargetKey = key)"
      />

      <div class="modal-actions">
        <button type="button" :disabled="controlsLocked" @click="$emit('close')">
          {{ t.cancel }}
        </button>
        <button type="button" class="primary" :disabled="!canSubmit" @click="submit">
          <span v-if="batch.submitting.value" class="spinner"></span>
          <Icon v-else name="plus" :size="18" />
          {{ t.storeSubmitAddIpaCount(batch.validCount.value) }}
        </button>
      </div>
    </div>

    <StoreTagPickerDialog
      v-if="pickerTargetItem"
      :tags="tags"
      :selected-ids="pickerTargetItem.tagIds"
      :apps-by-tag-id="appsByTagId"
      @close="pickerTargetKey = ''"
      @confirm="onTagsSelected"
    />

    <StoreAddInspectDialog
      v-if="inspectedItem"
      :item="inspectedItem"
      :errors="inspectedErrors"
      :controls-locked="controlsLocked"
      @close="inspectedKey = ''"
      @toggle-allow-same-version="batch.toggleAllowSameVersion"
    />
  </Modal>
</template>

<style scoped>
.add-ipa-dialog {
  display: flex;
  flex-direction: column;
  gap: var(--s4);
}
.drop-box {
  border: 1px dashed var(--line);
  border-radius: var(--r2);
  padding: var(--s5);
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--s3);
  text-align: center;
  background: var(--soft);
}
.drop-box.compact {
  padding: var(--s3) var(--s4);
  gap: var(--s2);
}
.drop-box.dragging {
  border-color: var(--accent);
  background: var(--selected);
}
.drop-box p {
  margin: 0;
  font-size: var(--sm);
  overflow-wrap: anywhere;
}
.drop-hint {
  display: none;
}
@media (hover: hover) and (pointer: fine) {
  .drop-hint {
    display: block;
  }
}
.progress-block {
  display: flex;
  flex-direction: column;
  gap: var(--s2);
}
.progress-row {
  display: flex;
  align-items: center;
  gap: var(--s2);
  margin: 0;
  font-size: var(--sm);
}
.progress-bar {
  width: 100%;
  height: 6px;
  border-radius: var(--pill);
  background: var(--soft);
  overflow: hidden;
}
.progress-fill {
  height: 100%;
  border-radius: var(--pill);
  background: var(--primary);
  transition: width var(--ease);
}
</style>
