<script setup lang="ts">
import { computed, onScopeDispose, reactive, ref, watch } from 'vue'
import { useTimeoutFn } from '@vueuse/core'
import { apiErrorCode } from '../api/errors.ts'
import { api } from '../api/http.ts'
import type { InstallationStage, Hosting, HostingItem, HostingPrepared } from '../api/types.ts'
import { useAlive } from '../composables/lifetime.ts'
import { useClientPagination } from '../composables/useClientPagination.ts'
import { useInstallation } from '../composables/useInstallation.ts'
import { usePageSizing } from '../composables/usePageSizing.ts'
import { formatVersion, purchaseDate } from '../i18n/format.ts'
import { errorText, language, t } from '../i18n/index.ts'
import { copyText } from '../platform/browser.ts'
import { ios, iosSafari } from '../platform/device.ts'
import { installationLink, installationTrace } from '../platform/installation.ts'
import { renderQrSvgDataUrl } from '../platform/qr.ts'
import { resolveWebrtcHosting } from '../platform/webrtcHost.ts'
import AppArtwork from '../components/AppArtwork.vue'
import DataTable from '../components/DataTable.vue'
import ErrorText from '../components/ErrorText.vue'
import Icon from '../components/Icon.vue'
import Modal from '../components/Modal.vue'
import MessageContent from '../components/MessageContent.vue'
import TableRow from '../components/TableRow.vue'
import type { TableColumn } from '../components/table.ts'

const copiedNoticeMs = 5_000

const props = defineProps<{ hosting: Hosting; publicMode: boolean; error?: string }>()
const emit = defineEmits<{ close: []; ended: [] }>()
const alive = useAlive()
const copying = ref(false)
const failure = ref('')
const installation = reactive(
  useInstallation(
    () => props.hosting.id,
    () => emit('ended'),
  ),
)
// iOS does not request apps it already has; the server reports them as skipped.
function completed(skipped: number) {
  if (skipped === 0) return t.value.installComplete
  if (skipped >= props.hosting.count) return t.value.installNothingRequested
  return t.value.installSkipped(skipped)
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
function fail(code: string) {
  if (!code || failure.value) return
  failure.value = code
  installation.stop()
}

watch(
  () => props.error,
  (code) => {
    if (code) fail(code)
  },
  { immediate: true },
)

const canInstall = iosSafari(navigator.userAgent, navigator.maxTouchPoints)
const canShowQr = !ios(navigator.userAgent, navigator.maxTouchPoints)
const hostingItems = computed<HostingItem[]>(() => props.hosting.items ?? [])
const hasMimicry = computed(() => hostingItems.value.some((item) => Boolean(item.productId)))
const { limit: hostingListLimit, choosePageSize: chooseHostingListPageSize } = usePageSizing(
  () => 'versions',
)
const hostingListPager = useClientPagination(() => hostingItems.value, {
  pageSize: hostingListLimit,
  choosePageSize: chooseHostingListPageSize,
})
const hostingListColumns = computed<TableColumn[]>(() => [
  {
    key: 'name',
    label: t.value.hostingMimicryListTitle,
    class: 'hosting-list-col-name',
    sortable: false,
  },
])
watch(
  () => props.hosting.id,
  () => {
    hostingListPager.pageIndex.value = 0
  },
)
function hostingRowIcon(item: HostingItem): string {
  return item.productId ? item.bundleIcon : item.icon
}
function hostingRowMimic(item: HostingItem): string {
  return item.productId && item.bundleName && item.bundleName !== item.name ? item.bundleName : ''
}
function hostingRowMeta(item: HostingItem): string {
  const ver = formatVersion(item.version, item.minimumOs, '')
  return [item.releasedAt ? purchaseDate(item.releasedAt) : '', ver].filter(Boolean).join('; ')
}
const linkTrace = installationTrace()
const qrState = ref<'ready' | 'unavailable'>('unavailable')
const qrSrc = ref('')
let qrObserved = false

function syncQr() {
  if (!canShowQr || failure.value || !props.hosting.qrUrl) {
    qrSrc.value = ''
    qrState.value = 'unavailable'
    return
  }
  qrSrc.value = renderQrSvgDataUrl(installationLink(props.hosting.qrUrl, linkTrace, language.value))
  qrState.value = qrSrc.value ? 'ready' : 'unavailable'
  if (qrState.value === 'ready' && !qrObserved) {
    qrObserved = true
    installation.observe(props.hosting.url, linkTrace)
  }
}

syncQr()
watch([() => props.hosting.qrUrl, failure, language], syncQr)

const { isPending: copied, start: showCopied } = useTimeoutFn(() => {}, copiedNoticeMs, {
  immediate: false,
})

const needsPrepare = Boolean(props.hosting.resolveWebrtc) && canInstall
const resolvedUrl = ref(needsPrepare ? '' : props.hosting.url)
const preparing = ref(needsPrepare)
const prepareError = ref('')
const prepareAbort = needsPrepare ? new AbortController() : undefined
let closeWebrtcPeer: (() => void) | undefined

if (prepareAbort) {
  void (async () => {
    try {
      const result = await resolveWebrtcHosting(props.hosting.id, prepareAbort.signal)
      if (prepareAbort.signal.aborted || !alive()) {
        result?.close()
        return
      }
      if (result) {
        resolvedUrl.value = result.url
        closeWebrtcPeer = result.close
        return
      }
      const prepared = await api.post<HostingPrepared>(
        `/hostings/${props.hosting.id}/prepare`,
        undefined,
        prepareAbort.signal,
      )
      if (!prepareAbort.signal.aborted && alive()) resolvedUrl.value = prepared.url
    } catch (err) {
      if (prepareAbort.signal.aborted || !alive()) return
      if (err instanceof DOMException && err.name === 'AbortError') return
      prepareError.value = apiErrorCode(err, 'delivery_verification_failed')
    } finally {
      if (alive()) preparing.value = false
    }
  })()
}

onScopeDispose(() => {
  prepareAbort?.abort()
  closeWebrtcPeer?.()
  closeWebrtcPeer = undefined
})

function install(event: MouseEvent) {
  if (!resolvedUrl.value) {
    event.preventDefault()
    return
  }
  // Set the native link synchronously: iOS must receive the handoff during
  // the user's activation, without waiting for Vue's DOM update or the API.
  const link = event.currentTarget as HTMLAnchorElement
  link.href = installation.start(resolvedUrl.value, language.value)
}

async function copy() {
  if (copying.value || preparing.value || prepareError.value || !resolvedUrl.value) return
  copying.value = true
  try {
    await copyText(installationLink(resolvedUrl.value, linkTrace, language.value))
    if (alive()) {
      showCopied()
      installation.observe(resolvedUrl.value, linkTrace)
    }
  } catch {
    if (alive()) fail('copy_failed')
  } finally {
    copying.value = false
  }
}
</script>
<template>
  <Modal :title="failure ? t.actionFailed : t.hostingTitle" @close="emit('close')">
    <MessageContent v-if="failure" :code="failure" @close="emit('close')" />
    <template v-else>
      <div v-if="hosting.targetAccount" class="hosting-target-banner">
        <span class="hosting-target-label">{{ t.hostingTargetKey }}</span>
        <strong class="hosting-target-value mono">{{ hosting.targetAccount }}</strong>
      </div>
      <p v-if="prepareError" class="installation-status installation-status-danger" role="alert">
        <ErrorText :code="prepareError" />
      </p>
      <div v-if="installation.visible" class="install-feedback">
        <p
          class="installation-status"
          :class="`installation-status-${installationTone}`"
          :role="installation.error || installation.warning ? 'alert' : 'status'"
          aria-atomic="true"
        >
          {{ installationMessage }}
        </p>
        <p class="muted">{{ t.installHomeScreen }}</p>
      </div>
      <template v-if="canInstall">
        <p v-if="!installation.visible && !prepareError">{{ t.hostingText }}</p>
        <p v-if="!prepareError">{{ t.hostingFallback }}</p>
      </template>
      <template v-else>
        <template v-if="qrState !== 'unavailable'">
          <p>{{ t.hostingQrIntro(publicMode) }}</p>
          <div class="hosting-qr-box">
            <img
              v-if="qrSrc"
              class="hosting-qr-image"
              :src="qrSrc"
              :alt="t.hostingQrAlt"
              width="200"
              height="200"
            />
          </div>
          <p>{{ t.hostingQrCopyAlternative }}</p>
        </template>
        <template v-else>
          <p>{{ t.hostingSafariRequired(publicMode) }}</p>
          <p>{{ t.hostingCopyAlternative }}</p>
        </template>
      </template>
      <div class="hosting-actions">
        <button v-if="canInstall && preparing" class="wide" disabled aria-busy="true">
          <span class="spinner" aria-hidden="true"></span>
          {{ t.hostingPreparing }}
        </button>
        <a
          v-else-if="canInstall && !prepareError"
          class="button wide"
          :href="resolvedUrl"
          @click="install"
        >
          <Icon name="download" :size="18" />
          {{ t.install }}
        </a>
        <button
          class="wide"
          :disabled="copying || preparing || Boolean(prepareError)"
          :aria-busy="copying"
          :class="{ pending: copying }"
          @click="copy"
        >
          <Icon :name="copied ? 'check' : 'copy'" :size="18" />
          <span aria-live="polite">{{ copied ? t.copied : t.copy }}</span>
        </button>
      </div>
      <div v-if="hostingItems.length > 0" class="hosting-apps-section">
        <div class="hosting-apps-table-host">
          <DataTable
            :columns="hostingListColumns"
            dense
            scrollable
            wrapper-class="hosting-apps-table-wrap"
            :aria-label="t.hostingMimicryListTitle"
            :empty="!hostingItems.length"
            :empty-text="t.noValue"
            :pagination="
              hostingItems.length > 1
                ? { ...hostingListPager.pagination(false), pending: '' }
                : undefined
            "
            @page-size="hostingListPager.choosePageSize"
            @navigate="hostingListPager.navigate"
          >
            <TableRow
              v-for="item in hostingListPager.pagedItems.value"
              :key="item.id"
              :label="item.name"
            >
              <td class="hosting-list-col-name">
                <div class="hosting-bundle-row">
                  <AppArtwork :src="hostingRowIcon(item)" class="hosting-bundle-icon" />
                  <div class="hosting-bundle-info">
                    <div class="hosting-row-title">
                      <strong>{{ item.name }}</strong>
                      <span v-if="hostingRowMimic(item)" class="hosting-row-mimic">
                        → {{ hostingRowMimic(item) }}
                      </span>
                    </div>
                    <small v-if="hostingRowMeta(item)" class="muted tabular">
                      {{ hostingRowMeta(item) }}
                    </small>
                  </div>
                </div>
              </td>
            </TableRow>
          </DataTable>
        </div>
        <p v-if="hasMimicry" class="muted hosting-product-note">{{ t.storeProductMimicryNote }}</p>
      </div>
    </template>
  </Modal>
</template>

<style scoped>
.hosting-target-banner {
  display: flex;
  flex-direction: column;
  gap: 1px;
  padding: 6px 10px;
  margin-bottom: var(--s3);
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
.hosting-bundle-row {
  display: flex;
  align-items: center;
  gap: var(--s2);
}
.hosting-bundle-icon {
  width: 24px;
  height: 24px;
  border-radius: 6px;
  flex-shrink: 0;
}
.hosting-bundle-icon :deep(svg) {
  width: 15px;
  height: 15px;
}
.hosting-bundle-info {
  display: grid;
  gap: 2px;
  min-width: 0;
  font-size: var(--sm);
}
.hosting-row-title {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  column-gap: var(--s1);
}
.hosting-bundle-info strong {
  font-weight: var(--medium);
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
}
.hosting-row-mimic {
  font-size: var(--xs);
  color: var(--muted);
  font-weight: var(--normal);
  overflow-wrap: anywhere;
}
.hosting-product-note {
  margin: 0;
  font-size: var(--xs);
  line-height: 1.45;
}
.hosting-apps-section {
  display: grid;
  gap: var(--s2);
  margin-top: var(--s3);
  min-width: 0;
}
.hosting-apps-table-host {
  min-width: 0;
}
.hosting-apps-table-host :deep(.hosting-apps-table-wrap) {
  overflow: auto;
  max-height: min(40vh, 260px);
}
.hosting-apps-table-host :deep(th.hosting-list-col-name) {
  width: auto;
}
.hosting-apps-table-host :deep(.page-size) {
  flex-wrap: wrap;
}
.hosting-qr-box {
  width: 216px;
  height: 216px;
  margin: var(--s3) auto;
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
  margin-bottom: var(--s4);
  overflow-wrap: anywhere;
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
@media (max-width: 600px) {
  .hosting-apps-table-host :deep(tbody tr) {
    grid-template-columns: minmax(0, 1fr);
    padding: var(--s2) var(--s3);
  }
}
</style>
