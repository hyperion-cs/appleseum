<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { apiErrorCode } from '../api/errors.ts'
import { api } from '../api/http.ts'
import type { DrmKeySummary, PackageDetails, ProfileSummary } from '../api/types.ts'
import { useAlive, useLatest } from '../composables/lifetime.ts'
import { useAction } from '../composables/useAction.ts'
import { bytes, date, formatVersion, purchaseDate } from '../i18n/format.ts'
import { errorText, t, useErrorMessage } from '../i18n/index.ts'
import Icon from '../components/Icon.vue'
import LibraryVersionModal from '../components/LibraryVersionModal.vue'
import MessageContent from '../components/MessageContent.vue'
import Modal from '../components/Modal.vue'
import OneTimeDrmDialog from './OneTimeDrmDialog.vue'
import SinfAnalyzerSection from './SinfAnalyzerSection.vue'
import type { Tone } from './sinfFormat.ts'

const props = defineProps<{
  id: string
  name?: string
  icon?: string
  mine?: boolean
  signedIn?: boolean
  serviceMode?: boolean
}>()
const emit = defineEmits<{ updated: []; close: [] }>()

const alive = useAlive()
const latest = useLatest()
const activeId = ref(props.id)
const details = ref<PackageDetails | null>(null)
const loading = ref(false)
const loadError = ref('')
const showAcquireKey = ref(false)
const showVersionModal = ref(false)
const sinfOpen = ref(false)

const { code: actionErrorCode } = useErrorMessage()
const { busy: actionBusy, run: runAction } = useAction(actionErrorCode)

const detailsQuery = () => (props.mine ? '?mine=true' : '')

async function load(id: string, preserveActionError = false) {
  const current = latest.start()
  const previousId = details.value?.id
  loading.value = true
  loadError.value = ''
  if (!preserveActionError) actionErrorCode.value = ''
  try {
    let result = await api.get<PackageDetails>('/library/details/' + id + detailsQuery())
    if (!current() || activeId.value !== id) return
    if (
      result.canManage &&
      ((result.fairPlay.encrypted &&
        result.fairPlay.sinf !== 'absent' &&
        result.fairPlay.canUnbind) ||
        (result.fairPlay.sinf === 'absent' && result.fairPlay.metadata === 'account'))
    ) {
      try {
        const updated = await api.post<PackageDetails>('/library/unbind/' + id + detailsQuery())
        if (!current() || activeId.value !== id) return
        result = updated
        emit('updated')
      } catch (e) {
        if (!current() || activeId.value !== id) return
        actionErrorCode.value = apiErrorCode(e)
      }
    }
    details.value = result
    if (result.id !== previousId || !result.sinfs.length) sinfOpen.value = false
  } catch (e) {
    if (current() && activeId.value === id) loadError.value = apiErrorCode(e)
  } finally {
    if (current() && activeId.value === id) loading.value = false
  }
}

watch(
  () => props.id,
  (id) => {
    activeId.value = id
    showVersionModal.value = false
    void load(id)
  },
  { immediate: true },
)

function openVersionModal() {
  if (!actionBusy.value && !loading.value) showVersionModal.value = true
}

function selectVersion(id: string) {
  showVersionModal.value = false
  if (id === activeId.value) return
  activeId.value = id
  void load(id)
}

async function unbindPackage() {
  if (!details.value || actionBusy.value || loading.value) return
  const id = details.value.id
  const current = latest.start()
  await runAction(async () => {
    const updated = await api.post<PackageDetails>('/library/unbind/' + id + detailsQuery())
    if (!current() || activeId.value !== id) return
    details.value = updated
    if (!updated.sinfs.length) sinfOpen.value = false
    emit('updated')
  })
}

async function fetchCurrentAccountDrmKey() {
  if (!details.value || actionBusy.value || loading.value || props.serviceMode) return
  const id = details.value.id
  const current = latest.start()
  await runAction(async () => {
    try {
      await api.post('/drm-keys/retry')
    } catch (e) {
      if (apiErrorCode(e) !== 'busy') throw e
    }
    const deadline = Date.now() + 120_000
    let summary = await api.get<ProfileSummary>('/profile')
    while (
      current() &&
      activeId.value === id &&
      summary.drm.status === 'pending' &&
      Date.now() < deadline
    ) {
      await new Promise((resolve) => setTimeout(resolve, 400))
      if (!current() || activeId.value !== id) return
      summary = await api.get<ProfileSummary>('/profile')
    }
    if (!current() || activeId.value !== id) return
    if (summary.drm.status !== 'ready') {
      actionErrorCode.value = summary.drm.error || 'drm_unavailable'
      return
    }
    const updated = await api.get<PackageDetails>('/library/details/' + id + detailsQuery())
    if (!current() || activeId.value !== id) return
    details.value = updated
    emit('updated')
  })
}

async function onKeyAcquired(key: DrmKeySummary) {
  showAcquireKey.value = false
  if (!alive() || !details.value) return
  const id = details.value.id
  const matches = details.value.sinfs.some(
    (s) => s.userHex.toLowerCase() === key.userHex.toLowerCase(),
  )
  if (matches && details.value.canManage) {
    await unbindPackage()
    if (!alive()) return
    if (actionErrorCode.value && activeId.value === id) {
      await load(id, true)
    }
  } else {
    await load(id)
    if (alive() && activeId.value === id) emit('updated')
  }
}

const codeSignBroken = computed(() =>
  Boolean(details.value?.codeSign.integrity && details.value.codeSign.integrity !== 'valid'),
)

const codeSignText = computed(() => {
  const cs = details.value?.codeSign
  if (!cs) return ''
  if (codeSignBroken.value) {
    const appleSigned = cs.status === 'apple_app_store' || cs.status === 'apple_developer'
    if (cs.status === 'self_signed' || appleSigned) {
      switch (cs.integrity) {
        case 'executable_mismatch':
          return appleSigned
            ? t.value.detailsCodeSignAppleBrokenExec
            : t.value.detailsCodeSignBrokenExec
        case 'metadata_mismatch':
          return appleSigned
            ? t.value.detailsCodeSignAppleBrokenMeta
            : t.value.detailsCodeSignBrokenMeta
        case 'mismatch':
          return appleSigned
            ? t.value.detailsCodeSignAppleBrokenBoth
            : t.value.detailsCodeSignBrokenBoth
      }
    }
  }
  switch (cs.status) {
    case 'apple_app_store':
      return t.value.detailsCodeSignAppStore
    case 'apple_developer':
      return t.value.detailsCodeSignDeveloper
    case 'self_signed':
      return t.value.detailsCodeSignSelfSigned
    case 'invalid':
      return t.value.detailsCodeSignInvalid
    case 'unsigned':
      return t.value.detailsCodeSignUnsigned
    default:
      return ''
  }
})

const codeSignMetaText = computed(() => {
  const cs = details.value?.codeSign
  if (!cs) return ''
  const parts: string[] = []
  if (codeSignBroken.value) {
    const origin =
      cs.status === 'apple_app_store'
        ? t.value.detailsCodeSignOriginAppStore
        : cs.status === 'apple_developer'
          ? t.value.detailsCodeSignOriginDeveloper
          : cs.status === 'self_signed'
            ? t.value.detailsCodeSignOriginSelfSigned
            : ''
    if (origin) parts.push(`${t.value.detailsCodeSignOriginPrefix} ${origin}`)
  }
  if (cs.signer) parts.push(cs.signer)
  if (cs.teamId) parts.push(t.value.detailsCodeSignTeam(cs.teamId))
  return parts.join('; ')
})

const codeSignBadge = computed<{ icon: string; tone: Tone }>(() => {
  const cs = details.value?.codeSign
  if (!cs) return { icon: 'unlock', tone: 'muted' }
  if (codeSignBroken.value) return { icon: 'unlock', tone: 'bad' }
  if (cs.status === 'apple_app_store') return { icon: 'lock', tone: 'ok' }
  if (cs.status === 'apple_developer') return { icon: 'lock', tone: 'warn' }
  return { icon: 'unlock', tone: 'bad' }
})

const sourceLabel = computed(() => {
  switch (details.value?.source) {
    case 'appstore':
      return t.value.detailsSourceAppStore
    case 'store':
      return t.value.detailsSourceStore
    case 'import':
      return t.value.detailsSourceImport
    default:
      return t.value.noValue
  }
})

const bindingText = computed(() => {
  const fp = details.value?.fairPlay
  if (!fp) return ''
  if (!fp.encrypted) return t.value.detailsBindingNone
  if (fp.sinf === 'absent' && fp.recipe === 'absent') return t.value.detailsBindingMissingLicense
  if (fp.sinf === 'absent' && fp.recipe === 'ready') {
    return fp.canBindCurrentAccount || fp.canBindAnyAccount
      ? t.value.detailsBindingUnboundCanBind
      : t.value.detailsBindingUnboundNeedKey
  }
  if (fp.recipe === 'ready') {
    return fp.canUnbind
      ? t.value.detailsBindingWithRecipeCanUnbind
      : t.value.detailsBindingWithRecipeNeedClean
  }
  if (fp.sinf === 'synthetic') return t.value.detailsBindingSynthetic
  return fp.canUnbind ? t.value.detailsBindingBoundCanUnbind : t.value.detailsBindingBoundPrompt
})

const bindingBadge = computed<{ icon: string; tone: Tone }>(() => {
  const d = details.value
  const fp = d?.fairPlay
  if (!fp || !d) return { icon: 'key', tone: 'muted' }
  if (!fp.encrypted) return { icon: 'checkCircle', tone: 'ok' }
  if (fp.sinf === 'absent' && fp.recipe === 'absent') return { icon: 'xCircle', tone: 'bad' }
  if (fp.sinf === 'absent' && fp.recipe === 'ready') {
    if (fp.portableVerify === 'mismatch') return { icon: 'xCircle', tone: 'bad' }
    return fp.canBindCurrentAccount || fp.canBindAnyAccount
      ? { icon: 'checkCircle', tone: 'ok' }
      : { icon: 'key', tone: 'warn' }
  }
  if (d.sinfs.length && d.sinfs.every((s) => s.userCurrent)) {
    return { icon: 'checkCircle', tone: 'ok' }
  }
  return { icon: 'key', tone: 'warn' }
})

const privacyText = computed(() => {
  switch (details.value?.fairPlay.privacy) {
    case 'clean':
      return t.value.detailsPrivacyClean
    case 'sinf_traces':
      return t.value.detailsPrivacySinfTraces
    case 'account_data':
      return t.value.detailsPrivacyAccountData
    default:
      return ''
  }
})

const privacyBadge = computed<{ icon: string; tone: Tone }>(() => {
  switch (details.value?.fairPlay.privacy) {
    case 'clean':
      return { icon: 'shieldCheck', tone: 'ok' }
    case 'account_data':
      return { icon: 'alertTriangle', tone: 'bad' }
    default:
      return { icon: 'alertTriangle', tone: 'warn' }
  }
})

const privacyMetaNote = computed(() => {
  const d = details.value
  if (!d || d.fairPlay.metadata !== 'account') return ''
  return d.sinfs.length > 0 ? t.value.detailsPrivacyMetaAndSinf : t.value.detailsPrivacyMetaOnly
})

const privacyHint = computed(() => {
  const d = details.value
  if (!d || d.fairPlay.privacy === 'clean') return ''
  if (!d.canManage) return t.value.detailsPrivacyHintOwnerOnly
  if (d.fairPlay.sinf !== 'absent') {
    return d.fairPlay.canUnbind
      ? t.value.detailsPrivacyHintUnbind
      : t.value.detailsPrivacyHintNeedKey
  }
  if (d.fairPlay.metadata === 'account') return t.value.detailsPrivacyHintRetryMeta
  return ''
})

const bindingDataNote = computed<{ icon: string; text: string } | null>(() => {
  const fp = details.value?.fairPlay
  if (!fp || fp.portableManifest === 'absent') return null
  if (fp.portableManifest === 'invalid') {
    return { icon: 'xCircle', text: t.value.detailsBindingDataInvalid }
  }
  if (fp.portableVerify === 'mismatch') {
    return { icon: 'xCircle', text: t.value.detailsBindingKeysMismatch }
  }
  return null
})

const versionText = computed(() => {
  const d = details.value
  if (!d) return ''
  return formatVersion(d.version, d.minimumOs, '')
})

const canManageUnbind = computed(() => {
  const d = details.value
  return Boolean(d && d.canManage && d.fairPlay.encrypted && d.fairPlay.sinf !== 'absent')
})

const isReadyPortable = computed(() => {
  const d = details.value
  return Boolean(
    d &&
    d.fairPlay.encrypted &&
    d.fairPlay.sinf === 'absent' &&
    d.fairPlay.recipe === 'ready' &&
    d.fairPlay.portableVerify !== 'mismatch',
  )
})

const canAcquireUnbindKey = computed(() =>
  Boolean(canManageUnbind.value && !details.value?.fairPlay.canUnbind && !props.serviceMode),
)

const canFetchBindKey = computed(() =>
  Boolean(
    isReadyPortable.value &&
    props.signedIn &&
    !props.serviceMode &&
    !details.value?.fairPlay.canBindCurrentAccount,
  ),
)

const canAddBindKey = computed(() =>
  Boolean(
    isReadyPortable.value &&
    !props.signedIn &&
    !props.serviceMode &&
    !details.value?.fairPlay.canBindAnyAccount,
  ),
)
</script>

<template>
  <Modal
    wide
    :dismissible="!actionBusy"
    :title="details?.name || name || t.appDetails"
    @close="emit('close')"
  >
    <p v-if="loading && !details" class="muted" role="status">{{ t.detailsLoading }}</p>
    <MessageContent v-else-if="loadError" :code="loadError" @close="emit('close')" />
    <div v-else-if="details" class="package-details" :aria-busy="loading">
      <div class="details-meta-card">
        <dl class="details-meta-row">
          <div class="details-meta-item">
            <dt>{{ t.detailsBundleId }}</dt>
            <dd class="mono">{{ details.bundle || t.noValue }}</dd>
          </div>
          <div v-if="details.developer || details.developerUrl" class="details-meta-item">
            <dt>{{ t.detailsDeveloper }}</dt>
            <dd>
              <a
                v-if="details.developerUrl"
                class="details-meta-link"
                :href="details.developerUrl"
                target="_blank"
                rel="noopener noreferrer"
              >
                {{ details.developer || details.developerUrl }}
              </a>
              <template v-else>{{ details.developer }}</template>
            </dd>
          </div>
          <div class="details-meta-item details-meta-compact">
            <dt>{{ t.detailsSource }}</dt>
            <dd :title="details.sourceStore || undefined">{{ sourceLabel }}</dd>
          </div>
        </dl>
        <dl class="details-meta-row">
          <div class="details-meta-item details-meta-compact">
            <dt>{{ t.detailsVersion }}</dt>
            <dd v-if="(details.versions?.length ?? 0) > 1" class="tabular">
              <button
                type="button"
                class="details-version-trigger"
                :disabled="actionBusy || loading"
                @click="openVersionModal"
              >
                <span>{{ versionText || t.noValue }}</span>
                <span class="details-version-more">
                  {{ t.moreVersions(details.versions.length - 1) }}
                </span>
                <Icon name="down" :size="14" />
              </button>
            </dd>
            <dd v-else class="tabular">{{ versionText || t.noValue }}</dd>
          </div>
          <div v-if="details.releasedAt" class="details-meta-item details-meta-compact">
            <dt>{{ t.detailsReleased }}</dt>
            <dd class="tabular">{{ purchaseDate(details.releasedAt) }}</dd>
          </div>
          <div class="details-meta-item details-meta-compact">
            <dt>{{ t.detailsSize }}</dt>
            <dd class="tabular">{{ bytes(details.size) }}</dd>
          </div>
          <div class="details-meta-item details-meta-compact">
            <dt>{{ t.detailsAdded }}</dt>
            <dd class="tabular">{{ date(details.createdAt) }}</dd>
          </div>
        </dl>
      </div>

      <div class="details-status-list">
        <div class="status-row">
          <div class="status-body">
            <span class="status-label">{{ t.detailsCodeSign }}</span>
            <div class="status-main" :class="'tone-' + codeSignBadge.tone">
              <Icon :name="codeSignBadge.icon" :size="18" />
              <span>{{ codeSignText }}</span>
            </div>
            <div v-if="codeSignMetaText" class="status-sub">
              {{ codeSignMetaText }}
            </div>
            <div v-if="codeSignBroken" class="status-sub">
              {{ t.detailsCodeSignBrokenHint }}
            </div>
          </div>
        </div>

        <div class="status-row">
          <div class="status-body">
            <span class="status-label">{{ t.detailsBinding }}</span>
            <div class="status-main" :class="'tone-' + bindingBadge.tone">
              <Icon :name="bindingBadge.icon" :size="18" />
              <span>{{ bindingText }}</span>
            </div>
            <div v-if="details.fairPlay.accountHint" class="status-sub mono">
              {{ t.detailsAccountHintPrefix }} {{ details.fairPlay.accountHint }}
            </div>
            <div v-if="bindingDataNote" class="status-sub status-inline-warn tone-bad">
              <Icon :name="bindingDataNote.icon" :size="14" />
              <span>{{ bindingDataNote.text }}</span>
            </div>
            <div v-if="actionErrorCode" class="tone-bad details-action-error" role="alert">
              {{ errorText(actionErrorCode) }}
            </div>
          </div>
          <div
            v-if="
              (canManageUnbind && details.fairPlay.canUnbind) ||
              canAcquireUnbindKey ||
              canFetchBindKey ||
              canAddBindKey
            "
            class="details-actions"
          >
            <button
              v-if="canManageUnbind && details.fairPlay.canUnbind"
              type="button"
              class="primary"
              :disabled="actionBusy || loading"
              @click="unbindPackage"
            >
              <span v-if="actionBusy" class="spinner"></span>
              {{ t.detailsUnbind }}
            </button>
            <button
              v-else-if="canAcquireUnbindKey"
              type="button"
              :disabled="actionBusy || loading"
              @click="!loading && (showAcquireKey = true)"
            >
              {{ t.detailsGetDrmKey }}
            </button>
            <button
              v-else-if="canFetchBindKey"
              type="button"
              :disabled="actionBusy || loading"
              @click="fetchCurrentAccountDrmKey"
            >
              <span v-if="actionBusy" class="spinner"></span>
              {{ t.detailsGetDrmKeyForBind }}
            </button>
            <button
              v-else-if="canAddBindKey"
              type="button"
              :disabled="actionBusy || loading"
              @click="!loading && (showAcquireKey = true)"
            >
              {{ t.detailsGetDrmKeyForBind }}
            </button>
          </div>
        </div>

        <div class="status-row">
          <div class="status-body">
            <span class="status-label">{{ t.detailsPrivacy }}</span>
            <div class="status-main" :class="'tone-' + privacyBadge.tone">
              <Icon :name="privacyBadge.icon" :size="18" />
              <span>{{ privacyText }}</span>
            </div>
            <div v-if="privacyMetaNote" class="status-sub">
              {{ privacyMetaNote }}
            </div>
            <div v-if="privacyHint" class="status-sub">
              {{ privacyHint }}
            </div>
          </div>
        </div>
      </div>

      <SinfAnalyzerSection
        v-model="sinfOpen"
        :sinfs="details.sinfs"
        :manifest-sinf-paths="details.fairPlay.manifestSinfPaths"
        :manifest-replication-count="details.fairPlay.manifestReplicationCount"
      />
    </div>
    <LibraryVersionModal
      v-if="showVersionModal && details && details.versions?.length > 1"
      :app-name="details.name"
      :app-icon="icon"
      :versions="details.versions"
      mode="single"
      :selected="[details.id]"
      @select="selectVersion"
      @close="showVersionModal = false"
    />
    <OneTimeDrmDialog
      v-if="!serviceMode && showAcquireKey"
      :account-hint="details?.fairPlay.accountHint"
      @acquired="onKeyAcquired"
      @close="showAcquireKey = false"
    />
  </Modal>
</template>

<style scoped>
.package-details {
  display: flex;
  flex-direction: column;
  gap: var(--s4);
  font-size: var(--sm);
}
.details-meta-card {
  display: flex;
  flex-direction: column;
  background: var(--soft);
  border: 1px solid var(--subtle-line);
  border-radius: var(--r2);
}
.details-meta-row {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  align-items: flex-start;
  gap: var(--s3) var(--s6);
  margin: 0;
  padding: var(--s3) var(--s4);
}
.details-meta-row + .details-meta-row {
  border-top: 1px solid var(--subtle-line);
}
.details-meta-item {
  flex: 0 1 auto;
  min-width: 0;
}
.details-meta-compact {
  flex: 0 0 auto;
}
.details-meta-item dt {
  font-size: var(--sm);
  color: var(--muted);
  white-space: nowrap;
}
.details-meta-item dd {
  margin: var(--s1) 0 0;
  font-size: var(--sm);
  font-weight: var(--medium);
  overflow-wrap: anywhere;
}
.details-meta-compact dd {
  white-space: nowrap;
}
.details-version-trigger {
  display: inline-flex;
  align-items: center;
  gap: var(--s1);
  min-height: 0;
  padding: 2px var(--s2);
  margin: -2px calc(-1 * var(--s2));
  border: 1px solid var(--subtle-line);
  border-radius: var(--r1);
  background: var(--surface);
  font: inherit;
  color: inherit;
}
.details-version-trigger:not(:disabled):hover {
  border-color: var(--accent);
}
.details-version-more {
  color: var(--muted);
  font-weight: var(--normal);
}
.details-meta-link {
  color: var(--accent);
  text-decoration: none;
}
.details-meta-link:hover {
  text-decoration: underline;
}
.tabular {
  font-variant-numeric: tabular-nums;
}
.details-status-list {
  border: 1px solid var(--subtle-line);
  border-radius: var(--r2);
  background: var(--surface);
  overflow: hidden;
}
.status-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--s3) var(--s4);
  padding: var(--s3) var(--s4);
  min-width: 0;
}
.status-row + .status-row {
  border-top: 1px solid var(--subtle-line);
}
.status-body {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: var(--s1);
}
.status-label {
  font-size: var(--sm);
  color: var(--muted);
}
.status-main {
  display: flex;
  align-items: flex-start;
  gap: var(--s2);
  font-size: var(--sm);
  font-weight: var(--medium);
  overflow-wrap: anywhere;
}
.status-main > svg {
  margin-top: 2px;
}
.status-sub {
  font-size: var(--xs);
  color: var(--muted);
  overflow-wrap: anywhere;
}
.status-inline-warn {
  display: inline-flex;
  align-items: flex-start;
  gap: var(--s1);
}
.status-inline-warn > svg {
  margin-top: 2px;
}
.tone-ok {
  color: var(--success);
}
.tone-warn {
  color: var(--warning);
}
.tone-bad {
  color: var(--danger);
}
.tone-muted {
  color: var(--muted);
}
.details-actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s2);
  flex-shrink: 0;
}
.details-action-error {
  font-size: var(--xs);
}
.mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  overflow-wrap: anywhere;
}
@media (max-width: 820px) {
  .details-meta-row {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--s3) var(--s4);
  }
}
@media (max-width: 600px) {
  .details-meta-row {
    grid-template-columns: minmax(0, 1fr);
  }
  .details-meta-item dt,
  .details-meta-compact dd {
    white-space: normal;
  }
  .status-row {
    flex-direction: column;
    align-items: stretch;
  }
  .details-actions > button {
    width: 100%;
  }
}
</style>
