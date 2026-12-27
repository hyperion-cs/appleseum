<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'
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
import Modal from '../components/Modal.vue'
import { deviceOptions } from './deviceOptions.ts'

const props = defineProps<{
  device: DeviceSummary
  models: DeviceModel[]
  osVersions: MacOsVersion[]
  state: State
}>()
const emit = defineEmits<{ updated: [device: DeviceSummary]; close: [] }>()

const inputId = useId()
const alive = useAlive()
const form = ref<DeviceSettings>({ ...props.device.settings })
const { code: errorCode, message: error } = useErrorMessage()
const { busy, run } = useAction(errorCode)

watch(
  () => props.device,
  (next) => {
    form.value = { ...next.settings }
    errorCode.value = ''
  },
)

const locked = computed(
  () =>
    props.state.auth.busy ||
    (props.device.current && Boolean(props.state.account) && props.state.auth.state === 'code') ||
    (props.device.current && props.state.downloadsActive),
)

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

function save() {
  if (busy.value || locked.value || !dirty.value) return
  return run(async () => {
    const updated = await api.put<DeviceSummary>('/admin/devices/' + props.device.id, form.value)
    if (!alive()) return
    emit('updated', updated)
  })
}

function close() {
  if (busy.value) return
  emit('close')
}
</script>

<template>
  <Modal wide :dismissible="!busy" :title="t.devicesDetailsTitle" @close="close">
    <form class="device-details-form" :aria-busy="busy" @submit.prevent="save">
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
            :disabled="busy || locked"
          />
        </div>
      </div>

      <section class="device-section" :aria-labelledby="inputId + '-identity'">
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
              {{ t.deviceId }}
              <FieldHelp :label="t.deviceId" :text="t.deviceIdHelp" />
            </dt>
            <dd class="device-identifier">{{ device.deviceId }}</dd>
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
              {{ t.deviceSerialNumber }}
              <FieldHelp :label="t.deviceSerialNumber" :text="t.deviceSerialNumberHelp" />
            </dt>
            <dd class="device-identifier">{{ device.serialNumber }}</dd>
          </div>
          <div class="profile-field">
            <dt>
              {{ t.deviceName }}
              <FieldHelp :label="t.deviceName" :text="t.deviceNameHelp" />
            </dt>
            <dd>{{ device.machineName }}</dd>
          </div>
          <div class="profile-field">
            <dt>{{ t.devicesUpdatedAt }}</dt>
            <dd>{{ date(device.updatedAt) }}</dd>
          </div>
        </dl>
      </section>

      <p v-if="errorCode" class="device-error" role="alert">{{ error }}</p>

      <div class="modal-actions">
        <button type="button" :disabled="busy" @click="close">{{ t.close }}</button>
        <button
          type="submit"
          class="primary"
          :disabled="busy || locked || !dirty"
          :aria-busy="busy"
        >
          <span v-if="busy" class="spinner"></span>
          {{ t.saveSettings }}
        </button>
      </div>
    </form>
  </Modal>
</template>

<style scoped>
.device-details-form {
  display: flex;
  flex-direction: column;
  gap: var(--s3);
  margin-top: 0;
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
  padding-top: var(--s3);
}
.device-section h3 {
  margin: 0 0 var(--s3);
  font-size: var(--md);
}
.device-details {
  margin: 0;
  gap: var(--s4) var(--s3);
}
.device-status-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--s2);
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
