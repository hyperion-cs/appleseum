import { computed, ref } from 'vue'
import { apiErrorCode } from '../api/errors.ts'
import { api } from '../api/http.ts'
import type {
  Account,
  DrmKeySummary,
  Hosting,
  HostingPreflight,
  HostingPreflightItem,
  HostingRequest,
  HostingUpdateRequest,
  Selection,
} from '../api/types.ts'
import { hostingSignatureReason, hostingSignatureTone } from './useCodeSignFormat.ts'
import {
  buildHostingTargets,
  defaultHostingTargetValue,
  hostingTargetSelectOptions,
  otherAccountOption,
  type HostingTargetCandidate,
} from './useDrmTargets.ts'
import { useAlive } from './lifetime.ts'
import { unbindPackages, unlockableBoundIds } from './unbind.ts'
import { t } from '../i18n/index.ts'

export interface HostingIssueRow {
  id: string
  name: string
  icon: string
  tone: 'danger' | 'warning'
  reason: string
}

function isForeignBound(item: HostingPreflightItem, targetHex: string): boolean {
  return (
    item.fairPlay === 'bound' && !(targetHex !== '' && item.sinfUserHex.toLowerCase() === targetHex)
  )
}

function isItemReady(item: HostingPreflightItem, targetHex: string, hasKey: boolean): boolean {
  if (item.signature !== 'ok') return false
  if (item.fairPlay === 'open') return true
  if (item.fairPlay === 'portable') return hasKey
  return item.fairPlay === 'bound' && !isForeignBound(item, targetHex)
}

export function canStartWithoutPrepare(
  preflight: HostingPreflight,
  target: HostingTargetCandidate | null,
): boolean {
  const hex = target?.userHex ?? ''
  const hasKey = Boolean(target?.dsid)
  return preflight.items.every((item) => isItemReady(item, hex, hasKey))
}

function candidateMatchesHosting(hosting: Hosting, c: HostingTargetCandidate): boolean {
  if (hosting.targetDsid !== '') return c.dsid === hosting.targetDsid
  if (hosting.targetAccount === '') return false
  if (c.userHex && hosting.targetAccount.toLowerCase().includes('0x' + c.userHex.toLowerCase()))
    return true
  return c.hint === hosting.targetAccount
}

function targetValueForHosting(
  hosting: Hosting | null,
  candidates: readonly HostingTargetCandidate[],
  keys: readonly DrmKeySummary[],
): string {
  if (hosting) {
    const match = candidates.find((c) => candidateMatchesHosting(hosting, c))
    if (match) return match.value
  }
  return defaultHostingTargetValue(candidates, keys)
}

function matchesActiveTarget(
  hosting: Hosting,
  target: HostingTargetCandidate | null,
  hasTargetSelector: boolean,
): boolean {
  if (!hasTargetSelector) return true
  if (!target) return false
  return candidateMatchesHosting(hosting, target)
}

export async function tryStartHosting(
  selection: Selection,
  preflight: HostingPreflight,
  currentAccount?: Account | null,
): Promise<Hosting | null> {
  const candidates = buildHostingTargets(preflight, currentAccount)
  const targetValue = defaultHostingTargetValue(candidates, preflight.keys)
  const target = candidates.find((c) => c.value === targetValue) ?? null
  if (!canStartWithoutPrepare(preflight, target)) return null
  return api.post<Hosting>('/hostings', {
    ids: selection.ids,
    filter: selection.filter,
    targetDsid: target?.dsid ?? '',
    autoStop: true,
    replaceId: '',
  } satisfies HostingRequest)
}

export function useHostingDialog(options: {
  initialHosting: Hosting | null
  selection: Selection | null
  initialPreflight: HostingPreflight | null
  currentAccount: () => Account | null | undefined
  serviceMode: () => boolean
  locked: () => boolean
  onMutate?: () => void
  onStarted: (hosting: Hosting) => void
  onHostingChanged: (hosting: Hosting) => void
  onPackagesUpdated: () => void
}) {
  const alive = useAlive()
  const activeHosting = ref<Hosting | null>(options.initialHosting)
  const preflight = ref<HostingPreflight | null>(options.initialPreflight)
  const showingIssues = ref(options.initialHosting === null)
  const showAcquireKey = ref(false)
  const acquireHint = ref('')
  const actionError = ref('')
  const busyAction = ref<'host' | 'retarget' | 'autoStop' | 'unbind' | 'acquire' | null>(null)
  const busy = computed(() => busyAction.value !== null)

  const candidates = computed(() =>
    preflight.value ? buildHostingTargets(preflight.value, options.currentAccount()) : [],
  )
  const targetValue = ref(
    preflight.value
      ? targetValueForHosting(activeHosting.value, candidates.value, preflight.value.keys)
      : '',
  )
  const keyOptions = computed(() => hostingTargetSelectOptions(candidates.value))
  const selectedTarget = computed(
    () => candidates.value.find((c) => c.value === targetValue.value) ?? null,
  )
  const hasKey = computed(() => Boolean(selectedTarget.value?.dsid))
  const targetUserHex = computed(() => selectedTarget.value?.userHex ?? '')
  const hasTargetSelector = computed(
    () =>
      preflight.value?.items.some(
        (item) => item.fairPlay === 'portable' || item.fairPlay === 'bound',
      ) ?? false,
  )
  const portableNeedsKey = computed(
    () =>
      (preflight.value?.items.some((item) => item.fairPlay === 'portable') ?? false) &&
      !hasKey.value,
  )
  const unbindableForeignItems = computed(
    () =>
      preflight.value?.items.filter(
        (item) => isForeignBound(item, targetUserHex.value) && item.canUnbind && item.canManage,
      ) ?? [],
  )
  const readyCount = computed(
    () =>
      preflight.value?.items.filter((item) => isItemReady(item, targetUserHex.value, hasKey.value))
        .length ?? 0,
  )
  const hasInstallBlockers = computed(
    () =>
      preflight.value?.items.some(
        (item) =>
          item.signature === 'invalid' ||
          item.fairPlay === 'missing_license' ||
          isForeignBound(item, targetUserHex.value),
      ) ?? false,
  )

  const issueRows = computed<HostingIssueRow[]>(() => {
    const rows: HostingIssueRow[] = []
    for (const item of preflight.value?.items ?? []) {
      const reasons: string[] = []
      let tone: 'danger' | 'warning' = 'warning'
      if (item.signature !== 'ok') {
        reasons.push(hostingSignatureReason(item, t.value))
        tone = hostingSignatureTone(item)
      }
      if (item.fairPlay === 'missing_license') {
        reasons.push(t.value.hostingIssueMissingLicense)
        tone = 'danger'
      } else if (isForeignBound(item, targetUserHex.value)) {
        const account = item.accountHint || (item.sinfUserHex ? '0x' + item.sinfUserHex : '')
        reasons.push(
          item.canUnbind && item.canManage
            ? t.value.hostingIssueForeignCanUnbind(account)
            : !item.canManage
              ? t.value.exportIssueBoundReadOnly(account)
              : t.value.hostingIssueForeignNeedKey(account),
        )
      }
      if (reasons.length > 0) {
        const name =
          item.productId && item.bundleName && item.bundleName !== item.name
            ? `${item.name} (${item.bundleName})`
            : item.name
        rows.push({ id: item.id, name, icon: item.icon, tone, reason: reasons.join('; ') })
      }
    }
    return rows
  })

  const hasProblems = computed(() => issueRows.value.length > 0)

  const effectiveSelection = computed<Selection | null>(() => {
    if (options.selection) return options.selection
    const ids = activeHosting.value?.items?.map((item) => item.id) ?? []
    return ids.length ? { ids, filter: null } : null
  })

  function syncHosting(next: Hosting) {
    if (busy.value) return
    activeHosting.value = next
    if (preflight.value && !showingIssues.value) {
      targetValue.value = targetValueForHosting(next, candidates.value, preflight.value.keys)
    }
  }

  async function loadPreflight(forceResetTarget = false) {
    const sel = effectiveSelection.value
    if (!sel) return
    const loaded = await api.post<HostingPreflight>('/hostings/preflight', sel)
    if (!alive()) return
    preflight.value = loaded
    const nextCandidates = buildHostingTargets(loaded, options.currentAccount())
    if (forceResetTarget || !nextCandidates.some((c) => c.value === targetValue.value)) {
      targetValue.value = targetValueForHosting(activeHosting.value, nextCandidates, loaded.keys)
    }
  }

  if (!preflight.value && activeHosting.value && !options.serviceMode()) {
    void loadPreflight(true).catch((e) => {
      if (alive()) actionError.value = apiErrorCode(e)
    })
  }

  async function runAction(
    kind: 'host' | 'retarget' | 'autoStop' | 'unbind' | 'acquire',
    fn: () => Promise<void>,
  ) {
    if (busyAction.value !== null) return
    options.onMutate?.()
    busyAction.value = kind
    actionError.value = ''
    try {
      await fn()
    } catch (e) {
      if (alive()) actionError.value = apiErrorCode(e)
    } finally {
      if (alive()) busyAction.value = null
    }
  }

  async function performApplyTarget(revertTo?: string) {
    const prev = activeHosting.value
    const sel = effectiveSelection.value
    if (!sel) return
    try {
      const started = await api.post<Hosting>('/hostings', {
        ids: sel.ids,
        filter: sel.filter,
        targetDsid: selectedTarget.value?.dsid ?? '',
        autoStop: prev ? prev.autoStop : true,
        replaceId: prev?.id ?? '',
      } satisfies HostingRequest)
      if (!alive()) return
      activeHosting.value = started
      showingIssues.value = false
      if (preflight.value && (started.targetDsid !== '' || started.targetAccount !== '')) {
        targetValue.value = targetValueForHosting(started, candidates.value, preflight.value.keys)
      }
      if (prev) options.onHostingChanged(started)
      else options.onStarted(started)
    } catch (e) {
      if (alive() && revertTo !== undefined) targetValue.value = revertTo
      throw e
    }
  }

  function applyTarget(revertTo?: string) {
    return runAction(activeHosting.value ? 'retarget' : 'host', () => performApplyTarget(revertTo))
  }

  function selectTarget(value: string) {
    if (busy.value || options.locked() || options.serviceMode()) return
    if (value === otherAccountOption) {
      openAcquire('')
      return
    }
    const prev = targetValue.value
    targetValue.value = value
    actionError.value = ''
    if (
      activeHosting.value &&
      matchesActiveTarget(activeHosting.value, selectedTarget.value, hasTargetSelector.value)
    ) {
      showingIssues.value = false
      return
    }
    if (!portableNeedsKey.value && !hasProblems.value) {
      void applyTarget(prev)
      return
    }
    showingIssues.value = true
  }

  function openAcquire(hint = '') {
    if (busy.value || options.locked() || options.serviceMode()) return
    acquireHint.value = hint
    showAcquireKey.value = true
  }

  function onKeyAcquired(key: DrmKeySummary) {
    showAcquireKey.value = false
    const prev = targetValue.value
    return runAction('acquire', async () => {
      await loadPreflight()
      if (!alive() || !preflight.value) return
      let unboundCount = 0
      const unlockIds = unlockableBoundIds(preflight.value.items)
      if (unlockIds.length > 0) {
        unboundCount = await unbindPackages(unlockIds, true)
        if (unboundCount > 0) {
          if (!alive()) return
          options.onPackagesUpdated()
          await loadPreflight()
          if (!alive()) return
        }
      }
      if (preflight.value?.keys.some((k) => k.dsid === key.dsid)) {
        targetValue.value = `key:${key.dsid}`
      }
      if (!portableNeedsKey.value && !hasProblems.value) {
        if (
          unboundCount === 0 &&
          activeHosting.value &&
          matchesActiveTarget(activeHosting.value, selectedTarget.value, hasTargetSelector.value)
        ) {
          showingIssues.value = false
          return
        }
        const revertTo = candidates.value.some((c) => c.value === prev) ? prev : undefined
        await performApplyTarget(revertTo)
      } else {
        showingIssues.value = true
      }
    })
  }

  function unbindForeign() {
    if (!unbindableForeignItems.value.length || busy.value) return
    const targetIds = unbindableForeignItems.value.map((item) => item.id)
    return runAction('unbind', async () => {
      let unbound = 0
      try {
        for (const id of targetIds) unbound += await unbindPackages([id])
      } finally {
        if (unbound > 0 && alive()) {
          await loadPreflight()
          if (alive()) options.onPackagesUpdated()
        }
      }
      if (alive() && !portableNeedsKey.value && !hasProblems.value) {
        await performApplyTarget()
      }
    })
  }

  function confirmHostAnyway() {
    if (portableNeedsKey.value || busy.value) return
    return applyTarget()
  }

  function toggleAutoStop(next: boolean) {
    const current = activeHosting.value
    if (!current || busy.value || options.locked() || options.serviceMode()) return
    if (current.autoStop === next) return
    return runAction('autoStop', async () => {
      const updated = await api.put<Hosting>(`/hostings/${current.id}`, {
        autoStop: next,
      } satisfies HostingUpdateRequest)
      if (!alive()) return
      activeHosting.value = updated
      options.onHostingChanged(updated)
    })
  }

  return {
    activeHosting,
    preflight,
    showingIssues,
    showAcquireKey,
    acquireHint,
    actionError,
    busyAction,
    busy,
    keyOptions,
    targetValue,
    selectedTarget,
    hasTargetSelector,
    portableNeedsKey,
    unbindableForeignItems,
    readyCount,
    hasInstallBlockers,
    issueRows,
    hasProblems,
    syncHosting,
    selectTarget,
    openAcquire,
    onKeyAcquired,
    unbindForeign,
    confirmHostAnyway,
    toggleAutoStop,
  }
}
