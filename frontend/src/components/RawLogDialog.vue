<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { apiErrorCode, isAbort } from '../api/errors.ts'
import { api, request } from '../api/http.ts'
import type { RawLogRequest, RawLogStatus } from '../api/types.ts'
import { useAlive } from '../composables/lifetime.ts'
import { useAction } from '../composables/useAction.ts'
import { fileSize } from '../i18n/format.ts'
import { t } from '../i18n/index.ts'
import { downloadFile } from '../platform/browser.ts'
import ConfirmationContent from './ConfirmationContent.vue'
import ErrorText from './ErrorText.vue'
import Icon from './Icon.vue'
import Modal from './Modal.vue'
import ToggleSwitch from './ToggleSwitch.vue'

const emit = defineEmits<{ close: [] }>()

const alive = useAlive()
const status = ref<RawLogStatus | null>(null)
const loading = ref(true)
const confirmingClear = ref(false)
const errorCode = ref('')
const action = useAction(errorCode)
const downloading = computed(() => action.running.value === 'download')
const clearing = computed(() => action.running.value === 'clear')
const controller = new AbortController()

const hasLogs = computed(() =>
  Boolean(status.value && (status.value.available || status.value.backups > 0)),
)

onBeforeUnmount(() => controller.abort())

onMounted(async () => {
  try {
    const next = await api.get<RawLogStatus>('/rawlog', controller.signal)
    if (alive()) status.value = next
  } catch (err) {
    if (alive() && !isAbort(err)) {
      errorCode.value = apiErrorCode(err)
    }
  } finally {
    if (alive()) loading.value = false
  }
})

function onToggle(next: boolean) {
  if (loading.value || status.value?.cli) return
  void action.run(async () => {
    const updated = await api.put<RawLogStatus>('/rawlog', {
      enabled: next,
    } satisfies RawLogRequest)
    if (alive()) status.value = updated
  }, 'toggle')
}

function onDownload() {
  if (loading.value || !status.value?.available) return
  void action.run(async () => {
    const response = await request<Blob>('GET', '/rawlog/file', {
      responseType: 'blob',
    })
    if (!alive()) return
    downloadFile(response.data, 'debug.log')
    const updated = await api
      .get<RawLogStatus>('/rawlog', controller.signal)
      .catch(() => status.value)
    if (alive()) status.value = updated
  }, 'download')
}

function openClear() {
  if (loading.value || action.busy.value || !hasLogs.value) return
  errorCode.value = ''
  confirmingClear.value = true
}

function cancelClear() {
  if (action.busy.value) return
  confirmingClear.value = false
  errorCode.value = ''
}

function onClear() {
  void action.run(async () => {
    const updated = await api.delete<RawLogStatus>('/rawlog')
    if (!alive()) return
    status.value = updated
    confirmingClear.value = false
  }, 'clear')
}
</script>

<template>
  <Modal
    :title="confirmingClear ? t.rawLogClearTitle : t.rawLogTitle"
    :dismissible="!action.busy.value"
    @close="confirmingClear ? cancelClear() : emit('close')"
  >
    <ConfirmationContent
      v-if="confirmingClear"
      :action="t.clearData"
      :busy="clearing"
      :error="errorCode"
      icon="trash"
      @close="cancelClear"
      @confirm="onClear"
    >
      <p>{{ t.rawLogClearConfirm }}</p>
    </ConfirmationContent>
    <div v-else class="rawlog-dialog">
      <p class="rawlog-hint">
        <Icon name="debug" :size="18" />
        <span>{{ status?.enabled ? t.rawLogDescriptionActive : t.rawLogDescription }}</span>
      </p>
      <div class="rawlog-card">
        <ToggleSwitch
          :label="t.rawLogRecording"
          :model-value="status?.enabled ?? false"
          :disabled="loading || action.busy.value || Boolean(status?.cli)"
          @update:model-value="onToggle"
        />
        <p v-if="status?.cli" class="muted rawlog-note">
          <Icon name="lock" :size="14" />
          <span>{{ t.rawLogCliManaged }}</span>
        </p>
        <p class="muted rawlog-meta">
          <template v-if="loading">{{ t.loading }}</template>
          <template v-else-if="status">
            <span class="rawlog-dot" :class="{ active: status.enabled }" aria-hidden="true"></span>
            <span class="rawlog-status">
              {{ status.enabled ? t.rawLogStatusActive : t.rawLogStatusInactive }}
            </span>
            <span aria-hidden="true">·</span>
            <span>
              <template v-if="status.available">
                {{ fileSize(status.size) }}
                <template v-if="status.backups > 0">
                  {{ ' ' + t.rawLogBackups(status.backups) }}
                </template>
              </template>
              <template v-else-if="status.backups > 0">
                {{ t.rawLogBackups(status.backups) }}
              </template>
              <template v-else>
                {{ t.rawLogFileUnavailable }}
              </template>
            </span>
          </template>
        </p>
      </div>
      <div v-if="errorCode" class="notice rawlog-notice" role="alert">
        <ErrorText :code="errorCode" />
      </div>
      <div class="modal-actions">
        <button
          type="button"
          class="danger rawlog-clear"
          :disabled="loading || action.busy.value || !hasLogs"
          @click="openClear"
        >
          <Icon name="trash" :size="16" />
          <span>{{ t.clearData }}</span>
        </button>
        <button type="button" :disabled="action.busy.value" @click="emit('close')">
          {{ t.close }}
        </button>
        <button
          type="button"
          class="primary"
          :disabled="loading || action.busy.value || !status?.available"
          :aria-busy="downloading"
          @click="onDownload"
        >
          <span v-if="downloading" class="spinner"></span>
          <Icon v-else name="download" :size="16" />
          <span>{{ t.rawLogDownload }}</span>
        </button>
      </div>
    </div>
  </Modal>
</template>

<style scoped>
.rawlog-dialog {
  display: flex;
  flex-direction: column;
  gap: var(--s3);
}
.rawlog-hint {
  display: flex;
  align-items: center;
  gap: var(--s2);
  margin: 0;
  font-size: var(--sm);
  color: var(--muted);
}
.rawlog-hint svg {
  flex-shrink: 0;
  color: var(--accent);
}
.rawlog-card {
  display: flex;
  flex-direction: column;
  gap: var(--s2);
  background: var(--soft);
  border-radius: var(--r2);
  padding: var(--s3) var(--s4);
}
.rawlog-note {
  display: flex;
  align-items: center;
  gap: var(--s1);
  margin: 0;
  font-size: var(--xs);
}
.rawlog-note svg {
  flex-shrink: 0;
}
.rawlog-meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--s2);
  margin: 0;
  font-size: var(--sm);
}
.rawlog-dot {
  width: 8px;
  height: 8px;
  border-radius: var(--pill);
  background: var(--muted);
  flex-shrink: 0;
}
.rawlog-dot.active {
  background: var(--success);
}
.rawlog-status {
  color: var(--text);
  font-weight: var(--medium);
}
.rawlog-notice {
  margin: 0;
}
.rawlog-clear {
  margin-right: auto;
}
@media (max-width: 600px) {
  .rawlog-clear {
    margin-right: 0;
  }
}
</style>
