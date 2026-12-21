<script setup lang="ts">
import { ref } from 'vue'
import { api } from '../api/http.ts'
import type { DeviceImportResult, DeviceSummary } from '../api/types.ts'
import { useAlive } from '../composables/lifetime.ts'
import { useAction } from '../composables/useAction.ts'
import { t, useErrorMessage } from '../i18n/index.ts'
import Modal from '../components/Modal.vue'

const emit = defineEmits<{
  created: [device: DeviceSummary]
  imported: [items: DeviceSummary[]]
  close: []
}>()

const maxDeviceFileBytes = 262_144

const alive = useAlive()
const fileInput = ref<HTMLInputElement>()
const importData = ref('')
const { code: errorCode, message: error } = useErrorMessage()
const { running: busyAction, busy, run } = useAction(errorCode)

function createDevice() {
  return run(async () => {
    const created = await api.post<DeviceSummary>('/admin/devices')
    if (!alive()) return
    emit('created', created)
  }, 'create')
}

function importPayload(raw: string, action: 'import' | 'file') {
  return run(async () => {
    const res = await api.post<DeviceImportResult>('/admin/devices/import', {
      data: raw,
    })
    if (!alive()) return
    emit('imported', res.items)
  }, action)
}

function submitImport() {
  if (!importData.value.trim()) return
  return importPayload(importData.value, 'import')
}

async function onFileSelected(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file || busy.value) return
  errorCode.value = ''
  if (file.size > maxDeviceFileBytes) {
    errorCode.value = 'invalid_device_data'
    return
  }
  let text: string
  try {
    text = await file.text()
  } catch {
    if (alive()) errorCode.value = 'invalid_device_data'
    return
  }
  if (!alive()) return
  if (!text.trim()) {
    errorCode.value = 'invalid_device_data'
    return
  }
  await importPayload(text, 'file')
}

function close() {
  if (busy.value) return
  emit('close')
}
</script>

<template>
  <Modal :dismissible="!busy" :title="t.devicesAddTitle" @close="close">
    <div class="device-add">
      <div class="device-add-block">
        <p class="muted">{{ t.devicesAddCreateHint }}</p>
        <button
          type="button"
          class="primary"
          :disabled="busy"
          :aria-busy="busyAction === 'create'"
          @click="createDevice"
        >
          <span v-if="busyAction === 'create'" class="spinner"></span>
          {{ t.devicesAddCreate }}
        </button>
      </div>

      <form class="device-add-block device-import-form" @submit.prevent="submitImport">
        <h3>{{ t.devicesImportHeading }}</h3>
        <textarea
          v-model="importData"
          rows="4"
          :disabled="busy"
          :aria-label="t.devicesImportData"
          :placeholder="t.devicesImportHint"
        ></textarea>
        <input
          ref="fileInput"
          class="visually-hidden"
          type="file"
          accept=".json,application/json"
          @change="onFileSelected"
        />
        <p v-if="errorCode" class="device-add-error" role="alert">{{ error }}</p>
        <div class="device-add-actions">
          <button
            type="button"
            :disabled="busy"
            :aria-busy="busyAction === 'file'"
            @click="fileInput?.click()"
          >
            <span v-if="busyAction === 'file'" class="spinner"></span>
            {{ t.settingsChooseFile }}
          </button>
          <button
            type="submit"
            class="primary"
            :disabled="busy || !importData.trim()"
            :aria-busy="busyAction === 'import'"
          >
            <span v-if="busyAction === 'import'" class="spinner"></span>
            {{ t.devicesImportAction }}
          </button>
        </div>
      </form>
    </div>
  </Modal>
</template>

<style scoped>
.device-add {
  display: flex;
  flex-direction: column;
  gap: var(--s4);
}
.device-add-block {
  display: flex;
  flex-direction: column;
  gap: var(--s2);
}
.device-add-block + .device-add-block {
  border-top: 1px solid var(--subtle-line);
  padding-top: var(--s3);
}
.device-add-block p,
.device-add-block h3 {
  margin: 0;
}
.device-add-block p {
  font-size: var(--sm);
}
.device-add-block h3 {
  font-size: var(--md);
}
.device-import-form {
  margin-top: 0;
}
.device-import-form textarea {
  width: 100%;
  resize: vertical;
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
}
.device-add-actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s2);
}
.device-add-actions > button {
  flex: 1 1 0;
}
.device-add-error {
  color: var(--danger);
  font-size: var(--sm);
}
.visually-hidden {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: hidden;
  clip: rect(0 0 0 0);
  white-space: nowrap;
}
</style>
