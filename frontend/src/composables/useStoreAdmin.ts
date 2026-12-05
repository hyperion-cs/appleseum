import { computed, onScopeDispose, ref, type Ref } from 'vue'
import { apiErrorCode, isAbort } from '../api/errors.ts'
import * as storeApi from '../api/storeAdmin.ts'
import {
  type App,
  type StoreAppUpdateRequest,
  type StoreOverview,
  type StorePublishResult,
  type StoreRepoRef,
  type StoreRepoSummary,
  type StoreTagSaveRequest,
  type StoreTokenCheckResult,
  type Tag,
  productName,
} from '../api/types.ts'
import { browserStorage } from '../platform/browser.ts'
import { useAlive, useLatest } from './lifetime.ts'
import { useAction } from './useAction.ts'

const repoStorageKey = productName + '.storeAdmin.repo'
const repoPartPattern = /^[A-Za-z0-9._-]{1,100}$/

export function parseRepoSlug(raw: string): StoreRepoRef | null {
  let value = raw.trim()
  if (!value) return null
  value = value.replace(/^(?:https?:\/\/)?github\.com\//i, '')
  value = value.replace(/\/+$/, '').replace(/\.git$/i, '')
  const parts = value.split('/')
  if (parts.length !== 2) return null
  const [owner, repo] = parts
  if (
    !owner ||
    !repo ||
    owner === '.' ||
    owner === '..' ||
    repo === '.' ||
    repo === '..' ||
    !repoPartPattern.test(owner) ||
    !repoPartPattern.test(repo)
  ) {
    return null
  }
  return { owner, repo }
}

function readSavedRepo(): string {
  try {
    return browserStorage.getItem(repoStorageKey) ?? ''
  } catch {
    return ''
  }
}

function writeSavedRepo(slug: string) {
  try {
    if (slug) browserStorage.setItem(repoStorageKey, slug)
    else browserStorage.removeItem(repoStorageKey)
  } catch {
    // Ignore storage restrictions.
  }
}

export function useStoreAdmin(errorCode: Ref<string>) {
  const alive = useAlive()
  const overviewOrder = useLatest()
  const action = useAction(errorCode)
  let overviewController: AbortController | null = null

  onScopeDispose(() => {
    overviewController?.abort()
    overviewController = null
  })

  const stores = ref<StoreRepoSummary[]>([])
  const defRepo = ref('')
  const selectedSlug = ref('')
  const overview = ref<StoreOverview | null>(null)
  const tokenCheck = ref<StoreTokenCheckResult | null>(null)
  const publishedResult = ref<StorePublishResult | null>(null)
  const loadingOverview = ref(false)
  const pushProgress = ref<storeApi.StoreIpaProgress | null>(null)

  const syncing = computed(() => action.running.value === 'sync')
  const pushing = computed(() => action.running.value === 'push')
  const selectedRepo = computed(() => parseRepoSlug(selectedSlug.value))
  const draftPathSet = computed(() => new Set(overview.value?.draftVersionPaths ?? []))
  const apps = computed(() => overview.value?.index?.apps ?? [])
  const tags = computed(() => overview.value?.index?.tags ?? [])
  const tagById = computed(() => {
    const map = new Map<string, Tag>()
    for (const tag of tags.value) map.set(tag.id, tag)
    return map
  })
  const appsByTagId = computed(() => {
    const map = new Map<string, App[]>()
    for (const app of apps.value) {
      for (const tid of app.tags ?? []) {
        const list = map.get(tid) ?? []
        list.push(app)
        map.set(tid, list)
      }
    }
    return map
  })

  function applyOverview(next: StoreOverview, clearPublish = true) {
    const slug = `${next.owner}/${next.repo}`
    if (selectedSlug.value && slug !== selectedSlug.value) return
    overviewOrder.cancel()
    overviewController?.abort()
    overviewController = null
    overview.value = next
    if (clearPublish) publishedResult.value = null
    stores.value = stores.value.map((item) =>
      item.id === slug
        ? {
            ...item,
            hasToken: next.hasToken,
            tokenSource: next.tokenSource,
            releaseId: next.draftReleaseId || next.latestTag,
            hasDraft: next.hasDraft,
            hasLocalChanges: next.hasLocalChanges,
            pendingUploads: next.pendingUploads,
            syncedAt: next.syncedAt,
          }
        : item,
    )
  }

  async function runValue<T>(name: string, fn: () => Promise<T>): Promise<T | null> {
    let result: T | null = null
    await action.run(async () => {
      result = await fn()
    }, name)
    return result
  }

  async function loadOverviewFor(owner: string, repo: string) {
    overviewController?.abort()
    const controller = new AbortController()
    overviewController = controller
    const current = overviewOrder.start()
    loadingOverview.value = true
    try {
      const next = await storeApi.getOverview(owner, repo, controller.signal)
      if (!alive() || !current()) return null
      applyOverview(next, false)
      return next
    } catch (error) {
      if (!alive() || !current() || isAbort(error)) return null
      errorCode.value = apiErrorCode(error)
      return null
    } finally {
      if (overviewController === controller) overviewController = null
      if (alive() && current()) loadingOverview.value = false
    }
  }

  function pickInitialSlug(items: StoreRepoSummary[], fallbackRepo: string): string {
    const candidates = [selectedSlug.value, readSavedRepo(), fallbackRepo, items[0]?.id ?? '']
    return candidates.find((slug) => slug && items.some((item) => item.id === slug)) ?? ''
  }

  async function refreshStores(): Promise<void> {
    const data = await storeApi.listStores()
    if (!alive()) return
    stores.value = data.stores
    defRepo.value = data.defRepo
    const chosen = pickInitialSlug(data.stores, data.defRepo)
    if (chosen !== selectedSlug.value) {
      overview.value = null
      tokenCheck.value = null
    }
    selectedSlug.value = chosen
    writeSavedRepo(chosen)
    const refRepo = parseRepoSlug(chosen)
    if (refRepo) {
      await loadOverviewFor(refRepo.owner, refRepo.repo)
    } else {
      overview.value = null
    }
  }

  async function loadStores() {
    errorCode.value = ''
    try {
      await refreshStores()
    } catch (error) {
      if (!alive() || isAbort(error)) return
      errorCode.value = apiErrorCode(error)
    }
  }

  async function selectStore(slug: string) {
    const refRepo = parseRepoSlug(slug)
    if (!refRepo) return
    const normalized = `${refRepo.owner}/${refRepo.repo}`
    selectedSlug.value = normalized
    writeSavedRepo(normalized)
    overview.value = null
    tokenCheck.value = null
    publishedResult.value = null
    errorCode.value = ''
    await loadOverviewFor(refRepo.owner, refRepo.repo)
  }

  async function addStore(owner: string, repo: string): Promise<boolean> {
    const added = await runValue('addStore', async () => {
      const next = await storeApi.addStore({ owner, repo })
      const list = await storeApi.listStores()
      if (!alive()) return false
      stores.value = list.stores
      defRepo.value = list.defRepo
      const slug = `${next.owner}/${next.repo}`
      selectedSlug.value = slug
      writeSavedRepo(slug)
      tokenCheck.value = null
      publishedResult.value = null
      applyOverview(next)
      return true
    })
    return added === true
  }

  async function removeStore(owner: string, repo: string): Promise<boolean> {
    const removed = await runValue('removeStore', async () => {
      await storeApi.removeStore(owner, repo)
      if (!alive()) return false
      const slug = `${owner}/${repo}`
      if (selectedSlug.value === slug) {
        selectedSlug.value = ''
        overview.value = null
        writeSavedRepo('')
      }
      tokenCheck.value = null
      publishedResult.value = null
      await refreshStores()
      return true
    })
    return removed === true
  }

  function currentRepo(): StoreRepoRef {
    if (!selectedRepo.value) throw new Error('no store selected')
    return selectedRepo.value
  }

  async function saveToken(token: string): Promise<StoreTokenCheckResult | null> {
    return runValue('saveToken', async () => {
      const repo = currentRepo()
      const res = await storeApi.setToken(repo.owner, repo.repo, token)
      if (!alive()) return res
      tokenCheck.value = res
      const next = await storeApi.getOverview(repo.owner, repo.repo)
      if (alive()) applyOverview(next, false)
      return res
    })
  }

  async function removeToken(): Promise<boolean> {
    const ok = await runValue('removeToken', async () => {
      const repo = currentRepo()
      await storeApi.deleteToken(repo.owner, repo.repo)
      if (!alive()) return false
      tokenCheck.value = null
      const next = await storeApi.getOverview(repo.owner, repo.repo)
      if (alive()) applyOverview(next, false)
      return true
    })
    return ok === true
  }

  async function verifyToken(): Promise<StoreTokenCheckResult | null> {
    return runValue('checkToken', async () => {
      const repo = currentRepo()
      const res = await storeApi.checkToken(repo.owner, repo.repo)
      if (alive()) tokenCheck.value = res
      return res
    })
  }

  async function sync(): Promise<StoreOverview | null> {
    return runValue('sync', async () => {
      const repo = currentRepo()
      const next = await storeApi.syncStore(repo.owner, repo.repo)
      if (alive()) applyOverview(next)
      return next
    })
  }

  async function pushDraft(): Promise<StoreOverview | null> {
    return runValue('push', async () => {
      const repo = currentRepo()
      pushProgress.value = { stage: 'syncing' }
      try {
        const next = await storeApi.pushDraft(repo.owner, repo.repo, (prog) => {
          if (alive()) pushProgress.value = prog
        })
        if (alive()) applyOverview(next)
        return next
      } finally {
        if (alive()) pushProgress.value = null
      }
    })
  }

  async function removeVersion(bundleId: string, cdHash: string): Promise<StoreOverview | null> {
    return runValue('removeVersion', async () => {
      const repo = currentRepo()
      const next = await storeApi.removeVersion(repo.owner, repo.repo, bundleId, cdHash)
      if (alive()) applyOverview(next)
      return next
    })
  }

  async function saveTag(req: StoreTagSaveRequest): Promise<StoreOverview | null> {
    return runValue('saveTag', async () => {
      const repo = currentRepo()
      const next = await storeApi.saveTag(repo.owner, repo.repo, req)
      if (alive()) applyOverview(next)
      return next
    })
  }

  async function deleteTag(tagId: string): Promise<StoreOverview | null> {
    return runValue('deleteTag', async () => {
      const repo = currentRepo()
      const next = await storeApi.deleteTag(repo.owner, repo.repo, tagId)
      if (alive()) applyOverview(next)
      return next
    })
  }

  async function updateApp(
    bundleId: string,
    req: StoreAppUpdateRequest,
  ): Promise<StoreOverview | null> {
    return runValue('updateApp', async () => {
      const repo = currentRepo()
      const next = await storeApi.updateApp(repo.owner, repo.repo, bundleId, req)
      if (alive()) applyOverview(next)
      return next
    })
  }

  async function publish(): Promise<StorePublishResult | null> {
    return runValue('publish', async () => {
      const repo = currentRepo()
      const res = await storeApi.publishStore(repo.owner, repo.repo)
      if (!alive()) return res
      publishedResult.value = res
      const next = await storeApi.getOverview(repo.owner, repo.repo)
      if (alive()) applyOverview(next, false)
      return res
    })
  }

  return {
    stores,
    defRepo,
    selectedSlug,
    selectedRepo,
    overview,
    tokenCheck,
    publishedResult,
    loadingOverview,
    syncing,
    pushing,
    busy: action.busy,
    pushProgress,
    draftPathSet,
    apps,
    tags,
    tagById,
    appsByTagId,
    loadStores,
    selectStore,
    applyOverview,
    addStore,
    removeStore,
    saveToken,
    removeToken,
    verifyToken,
    sync,
    pushDraft,
    removeVersion,
    saveTag,
    deleteTag,
    updateApp,
    publish,
  }
}
