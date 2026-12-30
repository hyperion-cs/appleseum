<script setup lang="ts">
import { computed, nextTick, ref, useId, watch } from 'vue'
import { api } from '../api/http.ts'
import type {
  DeviceModel,
  DeviceSettings,
  DeviceSummary,
  MacOsVersion,
  State,
} from '../api/types.ts'
import { useAlive } from '../composables/lifetime.ts'
import { useAction } from '../composables/useAction.ts'
import { date } from '../i18n/format.ts'
import { t, useErrorMessage } from '../i18n/index.ts'
import ChoiceSelect from '../components/ChoiceSelect.vue'
import FieldHelp from '../components/FieldHelp.vue'
import Icon from '../components/Icon.vue'
import MessageContent from '../components/MessageContent.vue'
import Modal, { waitModalClose } from '../components/Modal.vue'
import { deviceOptions } from './deviceOptions.ts'

const props = defineProps<{
  device: DeviceSummary
  models: DeviceModel[]
  osVersions: MacOsVersion[]
  state: State
}>()
const emit = defineEmits<{
  updated: [device: DeviceSummary]
  renamed: [device: DeviceSummary]
  reauth: []
  close: []
}>()

const reauthErrorCodes = new Set(['reauthentication_failed', 'sign_in_required', 'session_expired'])

const inputId = useId()
const alive = useAlive()
const form = ref<DeviceSettings>({ ...props.device.settings })
const editingName = ref(false)
const nameDraft = ref('')
const nameInputRef = ref<HTMLInputElement | null>(null)
const { code: errorCode, message: error } = useErrorMessage()
const { busy, run } = useAction(errorCode)
const renameErrorCode = ref('')
const renameReauthPending = ref(false)
const { busy: renaming, run: runRename } = useAction(renameErrorCode)
const working = computed(() => busy.value || renaming.value)

function resetRename() {
  editingName.value = false
  nameDraft.value = ''
  renameErrorCode.value = ''
  renameReauthPending.value = false
}

watch(
  () => props.device,
  (next, prev) => {
    const settingsChanged =
      !prev ||
      next.id !== prev.id ||
      next.settings.model !== prev.settings.model ||
      next.settings.osVersion !== prev.settings.osVersion ||
      next.settings.locale !== prev.settings.locale ||
      next.settings.timeZone !== prev.settings.timeZone
    if (settingsChanged) {
      form.value = { ...next.settings }
      errorCode.value = ''
    }
    if (!prev || next.id !== prev.id) resetRename()
  },
)

const locked = computed(
  () =>
    props.state.auth.busy ||
    (props.device.current && Boolean(props.state.account) && props.state.auth.state === 'code') ||
    (props.device.current && props.state.downloadsActive),
)
const controlsDisabled = computed(() => working.value || locked.value)
const canRename = computed(() =>
  Boolean(props.device.canRename && props.state.account && !locked.value),
)

watch(canRename, (allowed) => {
  if (!allowed && !renaming.value) {
    editingName.value = false
    nameDraft.value = ''
  }
})

type EditableDeviceField = 'model' | 'osVersion' | 'locale' | 'timeZone'

const fields = computed<{ key: EditableDeviceField; label: string; help: string }[]>(() => [
  ...(props.device.modelLocked
    ? []
    : [{ key: 'model' as const, label: t.value.deviceModel, help: t.value.deviceModelHelp }]),
  { key: 'osVersion', label: t.value.deviceOs, help: t.value.deviceOsHelp },
  { key: 'locale', label: t.value.deviceLocale, help: t.value.deviceLocaleHelp },
  { key: 'timeZone', label: t.value.deviceTimeZone, help: t.value.deviceTimeZoneHelp },
])

const dirty = computed(() =>
  fields.value.some(({ key }) => form.value[key] !== props.device.settings[key]),
)

const supportedVersions = computed(() => {
  const model = props.models.find((item) => item.id === form.value.model)
  return props.osVersions.filter((os) => {
    const major = Number(os.version.split('.')[0])
    return !model || (major >= model.minOs && major <= model.maxOs)
  })
})

watch(
  () => form.value.model,
  () => {
    const valid = supportedVersions.value.map((os) => os.version)
    if (valid.length && !valid.includes(form.value.osVersion)) form.value.osVersion = valid[0]!
  },
)

const choices = computed<Record<EditableDeviceField, { value: string; label: string }[]>>(() => {
  const options = deviceOptions(form.value)
  return {
    model: props.models.map((item) => ({ value: item.id, label: item.name })),
    osVersion: supportedVersions.value.map((os) => ({
      value: os.version,
      label: `macOS ${os.version}`,
    })),
    locale: options.locale,
    timeZone: options.timeZone,
  }
})

const provisioningLabel = computed(() => {
  if (props.device.provisioning === 'full') return t.value.deviceProvisioningFull
  if (props.device.provisioning === 'idms') return t.value.deviceProvisioningIdms
  return t.value.deviceProvisioningNone
})

async function startRename() {
  if (!canRename.value || working.value) return
  renameErrorCode.value = ''
  nameDraft.value = props.device.machineName
  editingName.value = true
  await nextTick()
  nameInputRef.value?.focus()
  nameInputRef.value?.select()
}

function cancelRename() {
  if (renaming.value) return
  resetRename()
}

function closeRenameError() {
  renameErrorCode.value = ''
  if (editingName.value) void nextTick(() => nameInputRef.value?.focus())
}

function saveRename() {
  if (!canRename.value || working.value) return
  renameErrorCode.value = ''
  return runRename(
    async () => {
      const updated = await api.put<DeviceSummary>('/admin/devices/' + props.device.id + '/name', {
        name: nameDraft.value.trim(),
      })
      if (!alive()) return
      resetRename()
      emit('renamed', updated)
    },
    'rename',
    {
      onError: (_e, code) => {
        if (reauthErrorCodes.has(code)) {
          renameReauthPending.value = true
          return true
        }
        return false
      },
    },
  )
}

async function confirmReauth() {
  const closed = waitModalClose()
  renameReauthPending.value = false
  await closed
  if (alive()) emit('reauth')
}

function save() {
  if (controlsDisabled.value || !dirty.value) return
  return run(async () => {
    const updated = await api.put<DeviceSummary>('/admin/devices/' + props.device.id, form.value)
    if (!alive()) return
    emit('updated', updated)
  })
}

function close() {
  if (working.value) return
  emit('close')
}
</script>

<template>
  <Modal wide :dismissible="!working" :title="t.devicesDetailsTitle" @close="close">
    <div class="device-details-layout" :aria-busy="working">
      <div class="device-header">
        <div class="device-icon-box" aria-hidden="true">
          <Icon name="laptop" :size="22" />
        </div>
        <form
          v-if="editingName"
          class="inline-rename-form device-name-form"
          @submit.prevent="saveRename"
        >
          <input
            ref="nameInputRef"
            v-model="nameDraft"
            type="text"
            maxlength="64"
            :placeholder="device.defMachineName"
            :aria-label="t.deviceName"
            :disabled="renaming"
            @keydown.esc.stop.prevent="cancelRename"
          />
          <button
            type="submit"
            class="icon-button"
            :disabled="renaming"
            :aria-busy="renaming"
            :aria-label="t.deviceRenameSave"
            :title="t.deviceRenameSave"
          >
            <span v-if="renaming" class="spinner"></span>
            <Icon v-else name="check" :size="16" />
          </button>
          <button
            type="button"
            class="icon-button"
            :disabled="renaming"
            :aria-label="t.cancel"
            :title="t.cancel"
            @click="cancelRename"
          >
            <Icon name="close" :size="16" />
          </button>
        </form>
        <div v-else class="device-header-copy">
          <div class="device-header-title">
            <strong>{{ device.machineName }}</strong>
            <button
              v-if="canRename"
              type="button"
              class="icon-button inline-rename-btn"
              :disabled="controlsDisabled"
              :aria-label="t.deviceRename"
              :title="t.deviceRename"
              @click="startRename"
            >
              <Icon name="edit" :size="16" />
            </button>
            <span v-if="device.current" class="device-badge">{{ t.devicesCurrentBadge }}</span>
          </div>
          <small v-if="!device.canRename || !state.account" class="muted device-default-name">
            {{ t.deviceRenameHint }}
          </small>
        </div>
      </div>

      <section class="device-section device-identity" :aria-labelledby="inputId + '-identity'">
        <h3 :id="inputId + '-identity'">{{ t.deviceIdentity }}</h3>
        <dl class="profile-details device-details">
          <div class="profile-field">
            <dt>
              {{ t.deviceProvisioning }}
              <FieldHelp :label="t.deviceProvisioning" :text="t.deviceProvisioningHelp" />
            </dt>
            <dd>
              <div class="device-status-row">
                <Icon
                  v-if="device.provisioning !== 'none'"
                  name="checkCircle"
                  :size="18"
                  class="device-status-ready"
                />
                <span>{{ provisioningLabel }}</span>
              </div>
            </dd>
          </div>
          <div v-if="device.modelLocked" class="profile-field">
            <dt>
              {{ t.deviceModel }}
              <FieldHelp :label="t.deviceModel" :text="t.deviceModelHelp" />
            </dt>
            <dd>{{ device.modelName }}</dd>
          </div>
          <div class="profile-field">
            <dt>
              {{ t.deviceSerialNumber }}
              <FieldHelp :label="t.deviceSerialNumber" :text="t.deviceSerialNumberHelp" />
            </dt>
            <dd class="device-identifier">{{ device.serialNumber }}</dd>
          </div>
          <div class="profile-field">
            <dt>
              GUID
              <FieldHelp label="GUID" :text="t.deviceGuidHelp" />
            </dt>
            <dd class="device-identifier">{{ device.guid }}</dd>
          </div>
          <div class="profile-field">
            <dt>
              {{ t.deviceId }}
              <FieldHelp :label="t.deviceId" :text="t.deviceIdHelp" />
            </dt>
            <dd class="device-identifier">{{ device.deviceId }}</dd>
          </div>
          <div class="profile-field">
            <dt>{{ t.devicesUpdatedAt }}</dt>
            <dd>{{ date(device.updatedAt) }}</dd>
          </div>
        </dl>
      </section>

      <form class="device-details-form" @submit.prevent="save">
        <section class="device-section" :aria-labelledby="inputId + '-settings'">
          <h3 :id="inputId + '-settings'">{{ t.deviceSettingsHeading }}</h3>
          <div :class="['device-fields', { 'model-locked': device.modelLocked }]">
            <div v-for="field in fields" :key="field.key" class="device-field">
              <div class="device-field-label">
                <label :for="inputId + '-' + field.key">{{ field.label }}</label>
                <FieldHelp :label="field.label" :text="field.help" />
              </div>
              <ChoiceSelect
                :id="inputId + '-' + field.key"
                v-model="form[field.key]"
                :label="field.label"
                :options="choices[field.key]"
                :disabled="controlsDisabled"
              />
            </div>
          </div>
        </section>

        <p v-if="errorCode" class="device-error" role="alert">{{ error }}</p>

        <div class="modal-actions">
          <button type="button" :disabled="working" @click="close">{{ t.close }}</button>
          <button
            type="submit"
            class="primary"
            :disabled="controlsDisabled || !dirty"
            :aria-busy="busy"
          >
            <span v-if="busy" class="spinner"></span>
            {{ t.saveSettings }}
          </button>
        </div>
      </form>
    </div>

    <Modal v-if="renameErrorCode" :title="t.deviceRenameFailedTitle" @close="closeRenameError">
      <MessageContent :code="renameErrorCode" @close="closeRenameError" />
    </Modal>
    <Modal
      v-else-if="renameReauthPending"
      :title="t.deviceRenameReauthTitle"
      @close="confirmReauth"
    >
      <MessageContent :message="t.deviceRenameReauthMessage" @close="confirmReauth" />
    </Modal>
  </Modal>
</template>

<style scoped>
.device-details-layout,
.device-details-form {
  display: flex;
  flex-direction: column;
  gap: var(--s4);
}
.device-details-form {
  gap: var(--s3);
  margin-top: 0;
}
.device-header,
.device-header-title,
.device-status-row {
  display: flex;
  align-items: center;
  min-width: 0;
}
.device-header {
  gap: var(--s3);
  padding-bottom: var(--s4);
  border-bottom: 1px solid var(--subtle-line);
}
.device-icon-box {
  width: var(--control);
  height: var(--control);
  border-radius: var(--r2);
  border: 1px solid var(--subtle-line);
  background: var(--soft);
  display: grid;
  place-items: center;
  flex-shrink: 0;
}
.device-header-copy,
.device-name-form {
  flex: 1 1 auto;
  min-width: 0;
}
.device-header-title,
.device-status-row {
  flex-wrap: wrap;
  gap: var(--s2);
}
.device-header-title strong {
  font-size: var(--md);
  line-height: 1.3;
  overflow-wrap: anywhere;
}
.device-default-name {
  display: block;
  margin-top: 2px;
  font-size: var(--xs);
  overflow-wrap: anywhere;
}
.device-details-form p {
  margin: 0;
  font-size: var(--sm);
}
.device-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: var(--s3);
  min-width: 0;
}
.device-fields.model-locked {
  grid-template-columns: repeat(3, minmax(0, 1fr));
}
.device-field {
  display: flex;
  flex-direction: column;
  gap: var(--s2);
  min-width: 0;
}
.device-field-label,
.device-details dt {
  display: flex;
  align-items: center;
  gap: var(--s1);
  min-height: var(--s5);
}
.device-field-label label {
  margin: 0;
}
.device-section {
  border-top: 1px solid var(--subtle-line);
  padding-top: var(--s4);
}
.device-section.device-identity {
  border-top: none;
  padding-top: 0;
}
.device-section h3 {
  margin: 0 0 var(--s3);
  font-size: var(--md);
}
.device-details {
  margin: 0;
  gap: var(--s4) var(--s3);
}
.device-status-ready {
  color: var(--success);
}
.device-identifier {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: var(--sm);
  overflow-wrap: anywhere;
}
.device-error {
  color: var(--danger);
  font-size: var(--sm);
}
@media (max-width: 600px) {
  .device-fields,
  .device-fields.model-locked {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
