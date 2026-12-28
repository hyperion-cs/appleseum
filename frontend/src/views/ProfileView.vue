<script setup lang="ts">
import { useTimeoutFn } from '@vueuse/core'
import { computed, onMounted, ref } from 'vue'
import { apiErrorCode, sessionEnded } from '../api/errors.ts'
import { api } from '../api/http.ts'
import type { State, ProfileSummary } from '../api/types.ts'
import { useLatest } from '../composables/lifetime.ts'
import { useAction } from '../composables/useAction.ts'
import { date, formatLogin, region } from '../i18n/format.ts'
import { errorText, t, useErrorMessage } from '../i18n/index.ts'
import DetailsListModal, { type DetailsListItem } from '../components/DetailsListModal.vue'
import Icon from '../components/Icon.vue'
import MessageDialog from '../components/MessageDialog.vue'

const drmPollIntervalMs = 1_500
const maxQuietPollErrors = 3

const props = defineProps<{ state: State; loggingOut: boolean }>()
const emit = defineEmits<{ logout: [] }>()
const latest = useLatest()
const profile = ref<ProfileSummary | null>(null)
const loading = ref(false)
const loginsModalOpen = ref(false)
const { code: errorCode } = useErrorMessage()
const { busy, run } = useAction(errorCode)
let quietPollErrors = 0

const { start: startPollTimer, stop: stopPolling } = useTimeoutFn(
  () => {
    void load(true)
  },
  drmPollIntervalMs,
  { immediate: false },
)

function schedulePoll() {
  stopPolling()
  if (profile.value?.drm.status !== 'pending' && !profile.value?.loginsPending) return
  startPollTimer()
}

const loginItems = computed<DetailsListItem[]>(() => {
  const src = profile.value?.logins?.length
    ? profile.value.logins
    : props.state.account?.email
      ? [props.state.account.email]
      : []
  return src.map((v) => {
    const label = formatLogin(v)
    return { id: v, label, searchTerms: label === v ? [label] : [label, v] }
  })
})

const fields = computed(() => {
  const { account } = props.state
  const signedInAt = account?.signedInAt
  return [
    { label: t.value.accountId, value: account?.id },
    { label: t.value.country, value: account?.country && region(account.country) },
    {
      label: t.value.profileCatalog,
      value:
        profile.value &&
        t.value.profileCatalogValue(profile.value.catalogApps, profile.value.delistedApps),
    },
    { label: t.value.profileSignedInAt, value: signedInAt && date(signedInAt) },
  ].filter((field) => field.value)
})

const drmText = computed(() => {
  const drm = profile.value?.drm
  if (!drm) return ''
  switch (drm.status) {
    case 'ready':
      return t.value.profileDrmReady
    case 'pending':
      return t.value.profileDrmPending
    case 'limit_reached':
      return t.value.profileDrmLimit
    case 'failed':
      return drm.error === 'drm_no_account_keys'
        ? t.value.profileDrmAbsentInAccount
        : t.value.profileDrmFailed
    default:
      return t.value.profileDrmAbsent
  }
})

const drmHint = computed(() => {
  const drm = profile.value?.drm
  if (!drm) return ''
  if (drm.status === 'limit_reached') return t.value.profileDrmLimitHint
  if (drm.status === 'failed' && drm.error) return errorText(drm.error)
  return ''
})

const drmCanRetry = computed(() => {
  const status = profile.value?.drm.status
  return Boolean(
    status && (status === 'failed' || status === 'limit_reached' || status === 'absent'),
  )
})

async function load(quiet = false) {
  if ((loading.value || busy.value) && !quiet) return
  const current = latest.start()
  if (!quiet) loading.value = true
  try {
    const value = await api.get<ProfileSummary>('/profile')
    if (!current()) return
    quietPollErrors = 0
    profile.value = value
    schedulePoll()
  } catch (e) {
    if (!current()) return
    const code = apiErrorCode(e)
    const authFailure = sessionEnded(code) || code === 'session_key_required'
    if (!quiet) {
      errorCode.value = code
    } else if (!authFailure && ++quietPollErrors < maxQuietPollErrors) {
      schedulePoll()
    } else {
      errorCode.value = code
    }
  } finally {
    if (current() && !quiet) loading.value = false
  }
}

function retryDrm() {
  if (loading.value || busy.value) return
  stopPolling()
  const current = latest.start()
  return run(async () => {
    await api.post('/drm-keys/retry')
    const value = await api.get<ProfileSummary>('/profile')
    if (!current()) return
    profile.value = value
    schedulePoll()
  })
}

onMounted(() => load())
</script>

<template>
  <section class="profile-section" :aria-label="t.profile">
    <div class="panel">
      <p v-if="loading && !profile" class="muted" role="status">{{ t.profileLoading }}</p>
      <dl class="profile-details">
        <div v-if="props.state.account?.name" class="profile-field">
          <dt>{{ t.profileName }}</dt>
          <dd>{{ props.state.account.name }}</dd>
        </div>
        <div v-if="loginItems.length > 0" class="profile-field">
          <dt>{{ t.profileLogin }}</dt>
          <dd>
            <div class="profile-login-row">
              <span>{{ loginItems[0].label }}</span>
              <button
                v-if="loginItems.length > 1"
                type="button"
                class="profile-login-more"
                :aria-label="t.profileLoginsTitle"
                :title="t.profileLoginsTitle"
                @click="loginsModalOpen = true"
              >
                {{ t.profileLoginsMore(loginItems.length - 1) }}
              </button>
            </div>
          </dd>
        </div>
        <div v-for="field in fields" :key="field.label" class="profile-field">
          <dt>{{ field.label }}</dt>
          <dd>{{ field.value }}</dd>
        </div>
        <div v-if="profile?.passwordSaved != null" class="profile-field">
          <dt>{{ t.profileAutoRelogin }}</dt>
          <dd>
            <div class="profile-drm-row">
              <Icon
                v-if="profile.passwordSaved"
                name="checkCircle"
                :size="18"
                class="profile-drm-ready"
              />
              <span>
                {{ profile.passwordSaved ? t.profileAutoReloginOn : t.profileAutoReloginOff }}
              </span>
            </div>
          </dd>
        </div>
        <div v-if="profile" class="profile-field profile-drm-field">
          <dt>{{ t.profileDrmKey }}</dt>
          <dd>
            <div class="profile-drm-row">
              <span v-if="profile.drm.status === 'pending'" class="spinner"></span>
              <Icon
                v-else-if="profile.drm.status === 'ready'"
                name="checkCircle"
                :size="18"
                class="profile-drm-ready"
              />
              <span>{{ drmText }}</span>
              <button
                v-if="drmCanRetry"
                type="button"
                class="profile-drm-retry"
                :disabled="busy || loading"
                @click="retryDrm"
              >
                <Icon name="refresh" :size="16" />
                {{ t.profileDrmRetry }}
              </button>
            </div>
            <div v-if="drmHint" class="muted profile-drm-hint">{{ drmHint }}</div>
          </dd>
        </div>
      </dl>
      <div class="profile-actions">
        <button class="danger" :disabled="loggingOut || busy" @click="emit('logout')">
          <Icon name="logout" :size="18" />
          {{ t.logout }}
        </button>
      </div>
    </div>
  </section>

  <DetailsListModal
    v-if="loginsModalOpen"
    :title="t.profileLoginsTitle"
    :column-label="t.profileLogin"
    :items="loginItems"
    @close="loginsModalOpen = false"
  />
  <MessageDialog v-if="errorCode" :code="errorCode" @close="errorCode = ''" />
</template>

<style>
.profile-section .panel {
  padding: var(--s4);
}
.profile-login-row {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--s2);
  max-width: 100%;
}
button.profile-login-more {
  height: var(--s6);
  min-height: 0;
  padding: 0 var(--s2);
  border-radius: var(--pill);
  background: transparent;
  color: var(--muted);
  font-size: var(--xs);
  flex-shrink: 0;
}
button.profile-login-more:not(:disabled):hover {
  background: var(--soft);
  color: var(--text);
}
.profile-drm-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--s2);
}
.profile-drm-ready {
  color: var(--success);
}
.profile-drm-hint {
  font-size: var(--xs);
  color: var(--muted);
  margin-top: var(--s1);
}
.profile-actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s2);
  justify-content: flex-end;
  padding-top: var(--s3);
  border-top: 1px solid var(--subtle-line);
}
@media (max-width: 600px) {
  .profile-actions {
    justify-content: flex-start;
  }
}
</style>
