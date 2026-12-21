<script setup lang="ts">
import { computed, onScopeDispose, reactive, ref, watch } from 'vue'
import { useTimeoutFn } from '@vueuse/core'
import { apiErrorCode } from '../api/errors.ts'
import { api } from '../api/http.ts'
import type {
  Hosting,
  HostingPreflight,
  HostingPrepared,
  InstallationStage,
  Selection,
  State,
} from '../api/types.ts'
import { useAlive, useLatest } from '../composables/lifetime.ts'
import { notifications } from '../composables/notifications.ts'
import { useHostingDialog } from '../composables/useHostingDialog.ts'
import { useInstallation } from '../composables/useInstallation.ts'
import { errorText, language, t } from '../i18n/index.ts'
import { copyText } from '../platform/browser.ts'
import { ios, iosSafari } from '../platform/device.ts'
import { installationLink, installationTrace } from '../platform/installation.ts'
import { renderQrSvgDataUrl } from '../platform/qr.ts'
import { resolveWebrtcHosting } from '../platform/webrtcHost.ts'
import ChoiceSelect from '../components/ChoiceSelect.vue'
import ErrorText from '../components/ErrorText.vue'
import Icon from '../components/Icon.vue'
import MessageContent from '../components/MessageContent.vue'
import Modal from '../components/Modal.vue'
import PreflightIssueList from '../components/PreflightIssueList.vue'
import ToggleSwitch from '../components/ToggleSwitch.vue'
import HostingAppsTable from './HostingAppsTable.vue'
import OneTimeDrmDialog from './OneTimeDrmDialog.vue'

const installCooldownMs = 1_500

const props = defineProps<{
  hosting: Hosting | null
  selection?: Selection | null
  initialPreflight?: HostingPreflight | null
  state: State
  error?: string
}>()
const emit = defineEmits<{
  close: []
  ended: []
  autoStopped: []
  started: [hosting: Hosting]
  changed: [hosting: Hosting]
  updated: []
}>()

const alive = useAlive()
const hostingPoll = useLatest()
const copying = ref(false)
const failure = ref('')
const autoStopped = ref(false)

const dialog = reactive(
  useHostingDialog({
    initialHosting: props.hosting,
    selection: props.selection ?? null,
    initialPreflight: props.initialPreflight ?? null,
    currentAccount: () => props.state.account,
    serviceMode: () => props.state.mode.service,
    locked: (): boolean => transferLocked.value,
    onMutate: () => hostingPoll.start(),
    onStarted: (started) => emit('started', started),
    onHostingChanged: (updated) => emit('changed', updated),
    onPackagesUpdated: () => emit('updated'),
  }),
)

const installation = reactive(
  useInstallation(
    (): string => dialog.activeHosting?.id ?? '',
    () => emit('ended'),
    () => {
      autoStopped.value = true
      emit('autoStopped')
    },
  ),
)

const {
  isPending: installCoolingDown,
  start: startInstallCooldown,
  stop: stopInstallCooldown,
} = useTimeoutFn(() => {}, installCooldownMs, { immediate: false })

const transferLocked = computed<boolean>(
  () =>
    autoStopped.value ||
    (!installation.error &&
      installation.stage !== 'waiting' &&
      installation.stage !== 'failed' &&
      installation.stage !== 'complete'),
)
const installationInFlight = computed(
  () =>
    !installation.error &&
    !installation.warning &&
    (installation.stage === 'manifest' ||
      installation.stage === 'waitingIpa' ||
      installation.stage === 'transferring'),
)
const hideDelivery = computed(
  () => Boolean(dialog.activeHosting?.autoStop) && installationInFlight.value,
)
const serviceMode = computed(() => props.state.mode.service)
const controlsLocked = computed(() => dialog.busy || transferLocked.value)
const retargeting = computed(
  () => dialog.busy && Boolean(dialog.activeHosting) && dialog.busyAction !== 'autoStop',
)
const installDisabled = computed(
  () => retargeting.value || installationInFlight.value || installCoolingDown.value,
)
const showingActiveHosting = computed(
  () =>
    Boolean(dialog.activeHosting) &&
    !failure.value &&
    !autoStopped.value &&
    (serviceMode.value || !dialog.showingIssues),
)
const showingPrepareIssues = computed(
  () => !failure.value && !autoStopped.value && !serviceMode.value && dialog.showingIssues,
)
const modalTitle = computed(() => {
  if (failure.value) return t.value.actionFailed
  if (autoStopped.value) return t.value.hostingStoppedTitle
  return showingPrepareIssues.value ? t.value.hostingPrepareTitle : t.value.hostingTitle
})

// Each state poll re-reads the hosting session on screen, which may have ended elsewhere.
watch(
  () => props.state,
  async () => {
    const id = dialog.activeHosting?.id
    if (!id || autoStopped.value || dialog.busy) return
    const currentPoll = hostingPoll.start()
    const isCurrent = () =>
      currentPoll() &&
      alive() &&
      dialog.activeHosting?.id === id &&
      !autoStopped.value &&
      !dialog.busy
    try {
      const current = await api.get<Hosting>('/hostings/' + id)
      if (isCurrent()) dialog.syncHosting(current)
    } catch (e) {
      const code = apiErrorCode(e, '')
      const ended = ['not_found', 'sign_in_required'].includes(code)
      const keep = code === 'not_found' && installation.observing
      if (ended && !keep && isCurrent()) emit('ended')
    }
  },
)

function completed(skipped: number) {
  const count = dialog.activeHosting?.count ?? 0
  if (skipped === 0) return t.value.installComplete
  return skipped >= count ? t.value.installNothingRequested : t.value.installSkipped(skipped)
}

const installationMessage = computed(() => {
  const problem = installation.error || installation.warning
  if (problem) return errorText(problem)
  const transferring = t.value.installTransferring(installation.progress?.percent ?? 0)
  const messages: Record<InstallationStage, string> = {
    waiting: t.value.installConfirm,
    manifest: t.value.installManifest,
    waitingIpa: t.value.installWaitingIpa,
    transferring,
    interrupted: transferring,
    failed: '',
    complete: completed(installation.progress?.skipped ?? 0),
  }
  return messages[installation.stage]
})

const installationTone = computed(() => {
  if (installation.error === 'installation_manifest_failed') return 'danger'
  if (installation.error || installation.warning) return 'warning'
  if (installation.stage === 'complete')
    return installation.progress?.skipped ? 'warning' : 'success'
  return 'info'
})

const installDeviceLabel = computed(() => {
  const device = installation.progress?.device
  if (!device) return ''
  const os = [device.osName, device.osVersion].filter(Boolean).join(' ')
  return [device.name, os].filter(Boolean).join('; ')
})

function fail(code: string) {
  if (!code || failure.value) return
  failure.value = code
  installation.stop()
}

watch(
  () => props.error,
  (code) => code && fail(code),
  { immediate: true },
)

const canInstall = iosSafari(navigator.userAgent, navigator.maxTouchPoints)
const isIos = ios(navigator.userAgent, navigator.maxTouchPoints)
const canShowQr = !isIos
const showHomeScreenHint = computed(
  () =>
    installation.stage === 'complete' ||
    installation.error === 'installation_status_expired' ||
    installation.error === 'installation_status_unavailable',
)
const resolvedUrl = ref('')
const preparing = ref(false)
const prepareError = ref('')
let prepareAbort: AbortController | undefined
let closeWebrtcPeer: (() => void) | undefined

function cleanupPrepare() {
  prepareAbort?.abort()
  prepareAbort = undefined
  closeWebrtcPeer?.()
  closeWebrtcPeer = undefined
}

watch(
  () =>
    [
      dialog.activeHosting?.id ?? '',
      dialog.activeHosting?.url ?? '',
      Boolean(dialog.activeHosting?.resolveWebrtc),
      showingActiveHosting.value,
    ] as const,
  ([id, url, resolveWebrtc, shown]) => {
    cleanupPrepare()
    if (!id || !shown) {
      resolvedUrl.value = ''
      preparing.value = false
      prepareError.value = ''
      return
    }
    const needsPrepare = resolveWebrtc && canInstall
    resolvedUrl.value = needsPrepare ? '' : url
    preparing.value = needsPrepare
    prepareError.value = ''
    if (!needsPrepare) return
    const abort = new AbortController()
    prepareAbort = abort
    void (async () => {
      try {
        const result = await resolveWebrtcHosting(id, abort.signal)
        if (abort.signal.aborted || !alive()) {
          result?.close()
          return
        }
        if (result) {
          resolvedUrl.value = result.url
          closeWebrtcPeer = result.close
          return
        }
        const prepared = await api.post<HostingPrepared>(
          `/hostings/${id}/prepare`,
          undefined,
          abort.signal,
        )
        if (!abort.signal.aborted && alive()) resolvedUrl.value = prepared.url
      } catch (err) {
        if (
          !abort.signal.aborted &&
          alive() &&
          !(err instanceof DOMException && err.name === 'AbortError')
        ) {
          prepareError.value = apiErrorCode(err, 'delivery_verification_failed')
        }
      } finally {
        if (alive() && prepareAbort === abort) preparing.value = false
      }
    })()
  },
  { immediate: true },
)
onScopeDispose(cleanupPrepare)

const linkTrace = ref(installationTrace())
const qrSrc = computed(() => {
  const qrUrl = dialog.activeHosting?.qrUrl
  return canShowQr && showingActiveHosting.value && qrUrl
    ? renderQrSvgDataUrl(installationLink(qrUrl, linkTrace.value, language.value))
    : ''
})
let qrObserved = false

watch(
  () =>
    [
      dialog.activeHosting?.id ?? '',
      dialog.activeHosting?.url ?? '',
      Boolean(qrSrc.value),
    ] as const,
  ([id, url, hasQr], prev) => {
    if (prev && id !== prev[0]) {
      installation.reset()
      stopInstallCooldown()
      linkTrace.value = installationTrace()
      qrObserved = false
    }
    if (hasQr && url && !qrObserved) {
      qrObserved = true
      installation.observe(url, linkTrace.value)
    }
  },
  { immediate: true },
)

watch(
  () =>
    [
      installation.error,
      installation.stage === 'complete',
      autoStopped.value,
      installation.observing,
    ] as const,
  ([err, done, stopped]) => {
    const url = dialog.activeHosting?.url
    if (
      (err || done) &&
      !stopped &&
      showingActiveHosting.value &&
      !installation.observing &&
      qrSrc.value &&
      url
    ) {
      linkTrace.value = installationTrace()
      installation.observe(url, linkTrace.value, true)
    }
  },
)

const copyDisabled = computed(
  () =>
    copying.value ||
    preparing.value ||
    retargeting.value ||
    Boolean(prepareError.value) ||
    !resolvedUrl.value,
)

function install(event: MouseEvent) {
  if (!resolvedUrl.value || installDisabled.value) {
    event.preventDefault()
    return
  }
  const link = event.currentTarget as HTMLAnchorElement
  link.href = installation.start(resolvedUrl.value, language.value)
  startInstallCooldown()
}

async function copy() {
  if (copyDisabled.value) return
  copying.value = true
  const preserve =
    !installation.observing && (Boolean(installation.error) || installation.stage === 'complete')
  const trace = preserve ? installationTrace() : linkTrace.value
  try {
    await copyText(installationLink(resolvedUrl.value, trace, language.value))
    if (alive()) {
      if (preserve) linkTrace.value = trace
      notifications.push({
        text: t.value.hostingLinkCopied,
        kind: 'info',
        durationMs: 3_000,
        slot: 'hosting-copy',
      })
      installation.observe(resolvedUrl.value, trace, preserve)
    }
  } catch {
    if (alive()) fail('copy_failed')
  } finally {
    copying.value = false
  }
}

const showTargetSelect = computed(() => {
  if (serviceMode.value || failure.value || autoStopped.value) return false
  return dialog.preflight ? dialog.hasTargetSelector : Boolean(dialog.activeHosting?.targetAccount)
})
</script>
<template>
  <Modal :dismissible="!dialog.busy" :title="modalTitle" @close="emit('close')">
    <MessageContent v-if="failure" :code="failure" @close="emit('close')" />
    <div v-else class="hosting-dialog">
      <div v-if="autoStopped" class="install-feedback">
        <div
          class="installation-status installation-status-success"
          role="status"
          aria-atomic="true"
        >
          <p
            v-if="installDeviceLabel"
            class="installation-device"
            :aria-label="t.installDevice(installDeviceLabel)"
          >
            <Icon name="smartphone" :size="16" />
            <span>{{ installDeviceLabel }}</span>
          </p>
          <p>{{ t.installCompleteAutoStopped }}</p>
        </div>
        <p class="muted">{{ t.installHomeScreen(isIos) }}</p>
      </div>
      <template v-else>
        <div
          v-if="serviceMode && dialog.activeHosting?.targetAccount"
          class="hosting-target-banner"
        >
          <span class="hosting-target-label">{{ t.hostingTargetKey }}</span>
          <strong class="hosting-target-value mono">
            {{ dialog.activeHosting.targetAccount }}
          </strong>
        </div>

        <label v-else-if="showTargetSelect" class="prepare-field">
          <span>{{ t.hostingTargetKey }}</span>
          <ChoiceSelect
            :model-value="dialog.preflight ? dialog.targetValue : ''"
            :label="t.hostingTargetKey"
            :options="dialog.preflight ? dialog.keyOptions : []"
            :summary="
              dialog.preflight
                ? dialog.selectedTarget
                  ? undefined
                  : t.hostingTargetNone
                : dialog.activeHosting?.targetAccount || t.hostingTargetNone
            "
            :disabled="controlsLocked || !dialog.preflight || dialog.keyOptions.length === 0"
            @update:model-value="dialog.selectTarget"
          />
        </label>

        <template v-if="showingPrepareIssues">
          <div v-if="dialog.portableNeedsKey" class="prepare-card prepare-danger">
            <p>
              {{
                dialog.selectedTarget
                  ? t.hostingPortableNeedKeyForSelected
                  : t.hostingPortableNeedKey
              }}
            </p>
            <div class="prepare-inline-actions">
              <button
                type="button"
                class="primary"
                :disabled="dialog.busy"
                @click="dialog.openAcquire(dialog.selectedTarget?.hint ?? '')"
              >
                {{ t.hostingGetDrmKey }}
              </button>
            </div>
          </div>

          <div v-else-if="dialog.readyCount > 0" class="prepare-card prepare-success">
            <p>
              {{
                dialog.issueRows.length === 0
                  ? t.hostingReady(dialog.readyCount)
                  : t.hostingReadyPartial(
                      dialog.readyCount,
                      dialog.readyCount + dialog.issueRows.length,
                    )
              }}
            </p>
          </div>

          <PreflightIssueList
            v-if="dialog.issueRows.length > 0"
            class="prepare-issues-block"
            table-class="prepare-table"
            :heading="
              dialog.hasInstallBlockers
                ? t.hostingIssuesHeading(dialog.issueRows.length)
                : t.hostingWarningsHeading(dialog.issueRows.length)
            "
            :rows="dialog.issueRows"
            :unbind-label="
              dialog.unbindableForeignItems.length > 0
                ? t.hostingUnbindAll(dialog.unbindableForeignItems.length)
                : undefined
            "
            :unbinding="dialog.busyAction === 'unbind'"
            :busy="dialog.busy"
            @unbind="dialog.unbindForeign"
          />

          <p v-if="dialog.actionError" class="prepare-error" role="alert">
            {{ errorText(dialog.actionError) }}
          </p>

          <div class="modal-actions">
            <button type="button" :disabled="dialog.busy" @click="emit('close')">
              {{ t.cancel }}
            </button>
            <button
              type="button"
              class="primary"
              :disabled="dialog.busy || dialog.portableNeedsKey"
              @click="dialog.confirmHostAnyway"
            >
              <span v-if="dialog.busyAction === 'host' || retargeting" class="spinner"></span>
              {{ dialog.hasProblems ? t.hostAnyway : t.host }}
            </button>
          </div>
        </template>

        <template v-else-if="dialog.activeHosting">
          <p v-if="dialog.actionError" class="prepare-error" role="alert">
            {{ errorText(dialog.actionError) }}
          </p>

          <div class="hosting-delivery-body" :class="{ 'hosting-retargeting': retargeting }">
            <p
              v-if="prepareError"
              class="installation-status installation-status-danger"
              role="alert"
            >
              <ErrorText :code="prepareError" />
            </p>
            <div v-if="installation.visible" class="install-feedback">
              <div
                class="installation-status"
                :class="`installation-status-${installationTone}`"
                :role="installation.error || installation.warning ? 'alert' : 'status'"
                aria-atomic="true"
              >
                <p
                  v-if="installDeviceLabel"
                  class="installation-device"
                  :aria-label="t.installDevice(installDeviceLabel)"
                >
                  <Icon name="smartphone" :size="16" />
                  <span>{{ installDeviceLabel }}</span>
                </p>
                <p>{{ installationMessage }}</p>
              </div>
              <p v-if="showHomeScreenHint" class="muted">{{ t.installHomeScreen(isIos) }}</p>
            </div>
            <template v-if="!hideDelivery">
              <template v-if="canInstall">
                <p v-if="!installation.visible && !prepareError">{{ t.hostingText }}</p>
                <button v-if="preparing" class="primary wide" disabled aria-busy="true">
                  <span class="spinner" aria-hidden="true"></span>
                  {{ t.hostingPreparing }}
                </button>
                <a
                  v-else-if="!prepareError"
                  class="button primary wide"
                  :class="{ disabled: installDisabled }"
                  :aria-disabled="installDisabled || undefined"
                  :tabindex="installDisabled ? -1 : undefined"
                  :href="resolvedUrl"
                  @click="install"
                >
                  <Icon name="download" :size="18" />
                  {{ t.install }}
                </a>
                <p v-if="!prepareError" class="hosting-copy-note">
                  {{ t.hostingFallbackBefore }}
                  <button
                    type="button"
                    class="inline-copy-link"
                    :disabled="copyDisabled"
                    :aria-busy="copying"
                    @click="copy"
                  >
                    {{ t.hostingCopyInline }}
                  </button>
                  {{ t.hostingFallbackAfter }}
                </p>
              </template>
              <template v-else-if="qrSrc">
                <p>{{ t.hostingQrIntro(state.mode.public) }}</p>
                <div class="hosting-qr-box">
                  <img
                    class="hosting-qr-image"
                    :src="qrSrc"
                    :alt="t.hostingQrAlt"
                    width="200"
                    height="200"
                  />
                </div>
                <p class="hosting-copy-note">
                  {{ t.hostingQrCopyBefore }}
                  <button
                    type="button"
                    class="inline-copy-link"
                    :disabled="copyDisabled"
                    :aria-busy="copying"
                    @click="copy"
                  >
                    {{ t.hostingCopyInline }}
                  </button>
                  {{ t.hostingQrCopyAfter }}
                </p>
              </template>
              <template v-else>
                <p>{{ t.hostingSafariRequired(state.mode.public) }}</p>
                <p>{{ t.hostingCopyAlternative }}</p>
                <div class="hosting-actions">
                  <button
                    class="wide"
                    :disabled="copyDisabled"
                    :aria-busy="copying"
                    :class="{ pending: copying }"
                    @click="copy"
                  >
                    <Icon name="copy" :size="18" />
                    <span>{{ t.copy }}</span>
                  </button>
                </div>
              </template>
            </template>
          </div>
        </template>
      </template>

      <HostingAppsTable
        v-if="dialog.activeHosting?.items?.length && !showingPrepareIssues"
        :hosting-id="dialog.activeHosting.id"
        :items="dialog.activeHosting.items"
      />

      <div
        v-if="!serviceMode && showingActiveHosting && dialog.activeHosting"
        class="prepare-field hosting-toggle-field"
      >
        <ToggleSwitch
          :model-value="dialog.activeHosting.autoStop"
          :label="t.hostingOneTime"
          :disabled="controlsLocked"
          @update:model-value="dialog.toggleAutoStop"
        />
        <small class="prepare-field-hint">{{ t.hostingOneTimeHint }}</small>
      </div>
    </div>

    <OneTimeDrmDialog
      v-if="dialog.showAcquireKey"
      :account-hint="dialog.acquireHint || undefined"
      @acquired="dialog.onKeyAcquired"
      @close="dialog.showAcquireKey = false"
    />
  </Modal>
</template>

<style scoped>
.hosting-dialog {
  display: flex;
  flex-direction: column;
  gap: var(--s3);
}
.prepare-field {
  display: flex;
  flex-direction: column;
  gap: var(--s1);
  min-width: 0;
  font-size: var(--sm);
}
.prepare-field-hint {
  color: var(--muted);
  font-size: var(--xs);
  line-height: 1.4;
}
.hosting-toggle-field {
  padding-top: var(--s3);
  border-top: 1px solid var(--subtle-line);
}
.prepare-card {
  border-radius: var(--r2);
  padding: var(--s3);
  font-size: var(--sm);
}
.prepare-card p {
  margin: 0;
  color: inherit;
  font-weight: var(--medium);
}
.prepare-success {
  background: var(--success-bg);
  color: var(--success);
}
.prepare-danger {
  background: var(--danger-bg);
  color: var(--danger);
}
.prepare-inline-actions {
  margin-top: var(--s2);
  display: flex;
  flex-wrap: wrap;
  gap: var(--s2);
}
.prepare-issues-block:not(:first-child) {
  margin-top: var(--s1);
  padding-top: var(--s3);
  border-top: 1px solid var(--subtle-line);
}
.prepare-error {
  color: var(--danger);
  font-size: var(--sm);
  margin: 0;
}
.hosting-retargeting {
  opacity: 0.55;
  pointer-events: none;
}
.hosting-target-banner {
  display: flex;
  flex-direction: column;
  gap: 1px;
  padding: 6px 10px;
  border-radius: var(--r2);
  background: color-mix(in srgb, var(--selected) 45%, transparent);
  border: 1px solid color-mix(in srgb, var(--accent) 40%, transparent);
}
.hosting-target-label {
  font-size: 11px;
  color: var(--accent);
}
.hosting-target-value {
  font-size: var(--xs);
  font-weight: var(--medium);
  color: var(--text);
  overflow-wrap: anywhere;
}
.hosting-delivery-body {
  display: flex;
  flex-direction: column;
  gap: var(--s3);
}
.hosting-delivery-body > p {
  margin: 0;
}
.hosting-copy-note {
  color: var(--muted);
}
.inline-copy-link {
  display: inline;
  min-height: 0;
  padding: 0;
  border: 0;
  border-radius: 2px;
  background: transparent;
  color: var(--accent);
  font: inherit;
  font-weight: var(--medium);
  white-space: normal;
  text-align: inherit;
  text-decoration: underline;
  text-underline-offset: 2px;
  vertical-align: baseline;
}
.inline-copy-link:not(:disabled):hover {
  background: transparent;
  opacity: 0.8;
}
.hosting-qr-box {
  width: 216px;
  height: 216px;
  margin: 0 auto;
  padding: var(--s2);
  border-radius: var(--r2);
  background: #ffffff;
  border: 1px solid var(--subtle-line);
  display: flex;
  align-items: center;
  justify-content: center;
}
.hosting-qr-image {
  display: block;
  width: 200px;
  height: 200px;
}
.installation-status {
  border-radius: var(--r2);
  padding: var(--s3) var(--s4);
  margin-bottom: var(--s2);
  font-size: var(--sm);
  line-height: 1.6;
  overflow-wrap: anywhere;
}
.installation-status p {
  margin: 0;
  color: inherit;
}
.installation-status > p + p {
  margin-top: var(--s1);
}
.installation-device {
  display: flex;
  align-items: center;
  gap: var(--s1);
}
.installation-device :deep(svg) {
  flex: none;
}
.install-feedback > :last-child {
  margin-bottom: 0;
}
.installation-status-info {
  color: var(--accent);
  background: var(--selected);
}
.installation-status-success {
  color: var(--success);
  background: var(--success-bg);
}
.installation-status-warning {
  color: var(--warning);
  background: var(--warning-bg);
}
.installation-status-danger {
  color: var(--danger);
  background: var(--danger-bg);
}
.installation-status-danger :deep(a) {
  color: inherit;
  text-decoration: underline;
}
.button.disabled {
  opacity: 0.55;
  pointer-events: none;
}
.modal-actions {
  margin-top: var(--s1);
}
@media (max-width: 600px) {
  .modal-actions {
    margin-top: 0;
  }
}
</style>
