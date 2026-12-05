import './httpEnvironment.ts'
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { effectScope, ref, watch } from 'vue'
import {
  type App,
  type StoreCheckResult,
  type StoreList,
  type StoreOverview,
  type StorePublishResult,
  type StoreTokenCheckResult,
} from '../src/api/types.ts'
import type { StoreIpaProgress } from '../src/api/storeAdmin.ts'
import { useStoreAddBatch } from '../src/composables/useStoreAddBatch.ts'
import { parseRepoSlug, useStoreAdmin } from '../src/composables/useStoreAdmin.ts'
import { errorText, language } from '../src/i18n/index.ts'

test('parseRepoSlug accepts owner/repo and GitHub URLs and rejects invalid values', () => {
  assert.deepEqual(parseRepoSlug('hyperion-cs/appleseum-store'), {
    owner: 'hyperion-cs',
    repo: 'appleseum-store',
  })
  assert.deepEqual(parseRepoSlug(' https://github.com/my-org/my.store.git/ '), {
    owner: 'my-org',
    repo: 'my.store',
  })
  assert.equal(parseRepoSlug(''), null)
  assert.equal(parseRepoSlug('onlyowner'), null)
  assert.equal(parseRepoSlug('../secret'), null)
  assert.equal(parseRepoSlug('owner/a/b'), null)
})

test('all store_* error codes map to localized messages in ru and en', () => {
  const codes = [
    'store_token_required',
    'store_token_rejected',
    'store_github_unavailable',
    'store_github_rejected',
    'store_repo_empty',
    'store_duplicate_cd_hash',
    'store_duplicate_version',
    'store_invalid_tag',
    'store_no_draft',
    'store_sync_conflict',
    'store_local_changes',
  ]
  const previous = language.value
  try {
    for (const lang of ['ru', 'en'] as const) {
      language.value = lang
      const fallback = errorText('error')
      for (const code of codes) {
        const message = errorText(code)
        assert.ok(message && message !== fallback, `${lang}: missing translation for ${code}`)
      }
    }
  } finally {
    language.value = previous
  }
})

test('useStoreAdmin orchestrates repo management, tokens, IPA checks, tags, app updates, and publish', async (t) => {
  const storage = new Map<string, string>()
  const prior = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: {
      getItem: (k: string) => storage.get(k) ?? null,
      setItem: (k: string, v: string) => {
        storage.set(k, v)
      },
      removeItem: (k: string) => {
        storage.delete(k)
      },
    },
  })
  t.after(() => {
    if (prior) Object.defineProperty(globalThis, 'localStorage', prior)
    else Reflect.deleteProperty(globalThis, 'localStorage')
  })

  const baseOverview: StoreOverview = {
    owner: 'hyperion-cs',
    repo: 'appleseum-store',
    hasToken: false,
    tokenSource: 'none',
    hasDraft: false,
    hasLocalChanges: false,
    pendingUploads: 0,
    draftReleaseId: '',
    draftTag: '',
    latestTag: '2026-12-03-001',
    syncedAt: '2026-12-03T12:00:00Z',
    releaseNotes: '',
    diff: { added: [], removed: [], tagsUpdated: [], appsUpdated: [] },
    index: {
      version: 1,
      store: {
        id: 'hyperion-cs/appleseum-store',
        name: 'Appleseum Store',
        description: '',
        homepage: '',
        filesUrl: 'https://github.com/hyperion-cs/appleseum-store/releases/download',
      },
      releaseId: '2026-12-03-001',
      icons: null,
      tags: [],
      apps: [
        {
          bundleId: 'com.example.app',
          appId: 123_456,
          name: 'Example App',
          artistName: 'Example Inc',
          artistId: 0,
          icon: '0123456789abcdef.png',
          tags: [],
          aliases: [],
          versions: [
            {
              version: '1.0.0',
              build: '100',
              minOs: '14.0',
              releasedAt: '2024-11-18T14:25:00Z',
              cdHash: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
              file: {
                path: '2026-12-03-001/com.example.app-1.0.0-100-11223344.ipa',
                size: 1_048_576,
                sha256: 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
              },
            },
          ],
        },
      ],
    },
    draftVersionPaths: [],
  }

  let currentOverview: StoreOverview = structuredClone(baseOverview)
  const requests: Array<{ method: string; path: string; headers?: Record<string, string> }> = []

  t.mock.method(globalThis, 'fetch', async (path: string, init?: RequestInit) => {
    const method = init?.method ?? 'GET'
    requests.push({ method, path, headers: init?.headers as Record<string, string> | undefined })

    if (method === 'GET' && path === '/api/store-admin/stores') {
      const body: StoreList = {
        defRepo: 'hyperion-cs/appleseum-store',
        stores: [
          {
            owner: 'hyperion-cs',
            repo: 'appleseum-store',
            id: 'hyperion-cs/appleseum-store',
            hasToken: currentOverview.hasToken,
            tokenSource: currentOverview.tokenSource,
            releaseId: currentOverview.draftReleaseId || currentOverview.latestTag,
            hasDraft: currentOverview.hasDraft,
            hasLocalChanges: currentOverview.hasLocalChanges,
            pendingUploads: currentOverview.pendingUploads,
            syncedAt: currentOverview.syncedAt,
          },
        ],
      }
      return Response.json(body)
    }
    if (method === 'POST' && path === '/api/store-admin/stores') {
      const added: StoreOverview = {
        ...structuredClone(baseOverview),
        owner: 'acme',
        repo: 'store',
      }
      currentOverview = added
      return Response.json(added, { status: 201 })
    }
    if (method === 'DELETE' && path === '/api/store-admin/stores/acme/store') {
      currentOverview = structuredClone(baseOverview)
      return new Response(null, { status: 204 })
    }
    if (method === 'GET' && path === '/api/store-admin/stores/hyperion-cs/appleseum-store') {
      return Response.json(currentOverview)
    }
    if (method === 'PUT' && path === '/api/store-admin/stores/hyperion-cs/appleseum-store/token') {
      currentOverview = { ...currentOverview, hasToken: true, tokenSource: 'db' }
      const res: StoreTokenCheckResult = { ok: true, canWrite: true, login: 'octocat', error: '' }
      return Response.json(res)
    }
    if (
      method === 'POST' &&
      path === '/api/store-admin/stores/hyperion-cs/appleseum-store/token/check'
    ) {
      const res: StoreTokenCheckResult = { ok: true, canWrite: true, login: 'octocat', error: '' }
      return Response.json(res)
    }
    if (
      method === 'DELETE' &&
      path === '/api/store-admin/stores/hyperion-cs/appleseum-store/token'
    ) {
      currentOverview = { ...currentOverview, hasToken: false, tokenSource: 'none' }
      return new Response(null, { status: 204 })
    }
    if (method === 'POST' && path === '/api/store-admin/stores/hyperion-cs/appleseum-store/sync') {
      currentOverview = { ...currentOverview, syncedAt: '2026-12-04T10:00:00Z' }
      return Response.json(currentOverview)
    }
    if (
      method === 'DELETE' &&
      path ===
        '/api/store-admin/stores/hyperion-cs/appleseum-store/versions/com.example.app/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
    ) {
      return Response.json(currentOverview)
    }
    if (method === 'POST' && path === '/api/store-admin/stores/hyperion-cs/appleseum-store/tags') {
      const tagId = '11111111-1111-4111-8111-111111111111'
      currentOverview = {
        ...currentOverview,
        index: {
          ...currentOverview.index!,
          tags: [
            {
              id: tagId,
              name: 'Main Tag',
              color: 'purple',
              weight: 100,
              aliases: ['Example'],
            },
          ],
          apps: currentOverview.index!.apps.map((app) =>
            app.bundleId === 'com.example.app' ? { ...app, tags: [tagId] } : app,
          ),
        },
      }
      return Response.json(currentOverview)
    }
    if (
      method === 'PUT' &&
      path === '/api/store-admin/stores/hyperion-cs/appleseum-store/apps/com.example.app'
    ) {
      const payload = JSON.parse(String(init?.body ?? '{}')) as {
        name?: string
        tags: string[]
        aliases: string[]
      }
      currentOverview = {
        ...currentOverview,
        index: {
          ...currentOverview.index!,
          apps: currentOverview.index!.apps.map((app) =>
            app.bundleId === 'com.example.app'
              ? {
                  ...app,
                  name: payload.name || app.name,
                  tags: payload.tags,
                  aliases: payload.aliases,
                }
              : app,
          ),
        },
      }
      return Response.json(currentOverview)
    }
    if (
      method === 'DELETE' &&
      path ===
        '/api/store-admin/stores/hyperion-cs/appleseum-store/tags/11111111-1111-4111-8111-111111111111'
    ) {
      currentOverview = {
        ...currentOverview,
        index: {
          ...currentOverview.index!,
          tags: [],
          apps: currentOverview.index!.apps.map((app) => ({ ...app, tags: [] })),
        },
      }
      return Response.json(currentOverview)
    }
    if (
      method === 'POST' &&
      path === '/api/store-admin/stores/hyperion-cs/appleseum-store/publish'
    ) {
      currentOverview = { ...currentOverview, hasDraft: false, latestTag: '2026-12-04-001' }
      const pub: StorePublishResult = {
        releaseId: '2026-12-04-001',
        url: 'https://github.com/hyperion-cs/appleseum-store/releases/tag/2026-12-04-001',
      }
      return Response.json(pub)
    }
    throw new Error(`Unexpected fetch: ${method} ${path}`)
  })

  const scope = effectScope()
  t.after(() => scope.stop())
  const errorCode = ref('')
  const store = scope.run(() => useStoreAdmin(errorCode))!

  await store.loadStores()
  assert.equal(store.selectedSlug.value, 'hyperion-cs/appleseum-store')
  assert.equal(store.apps.value.length, 1)

  await store.saveToken('github_pat_secret')
  assert.equal(store.tokenCheck.value?.canWrite, true)
  assert.equal(store.overview.value?.hasToken, true)

  await store.verifyToken()
  assert.equal(store.tokenCheck.value?.login, 'octocat')

  await store.sync()
  assert.equal(store.overview.value?.syncedAt, '2026-12-04T10:00:00Z')

  await store.saveTag({
    id: '',
    name: 'Main Tag',
    color: 'purple',
    weight: 100,
    aliases: ['Example'],
    apps: ['com.example.app'],
  })
  assert.equal(store.tags.value.length, 1)
  assert.equal(store.tags.value[0]?.weight, 100)
  assert.equal(store.appsByTagId.value.get('11111111-1111-4111-8111-111111111111')?.length, 1)
  await store.updateApp('com.example.app', {
    name: 'Renamed Example',
    tags: ['11111111-1111-4111-8111-111111111111'],
    aliases: ['PrivateAlias'],
  })
  assert.equal(store.apps.value[0]?.name, 'Renamed Example')
  assert.deepEqual(store.apps.value[0]?.aliases, ['PrivateAlias'])
  await store.deleteTag('11111111-1111-4111-8111-111111111111')
  assert.equal(store.tags.value.length, 0)

  await store.removeVersion('com.example.app', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa')

  const pub = await store.publish()
  assert.equal(pub?.releaseId, '2026-12-04-001')
  assert.equal(store.publishedResult.value?.releaseId, '2026-12-04-001')
  assert.equal(store.overview.value?.hasDraft, false)

  await store.removeToken()
  assert.equal(store.overview.value?.hasToken, false)

  assert.equal(await store.addStore('acme', 'store'), true)
  assert.equal(store.selectedSlug.value, 'acme/store')
  assert.equal(await store.removeStore('acme', 'store'), true)
  assert.equal(store.selectedSlug.value, 'hyperion-cs/appleseum-store')
  assert.equal(errorCode.value, '')
})

test('pushDraft streams server stages and multi-file byte progress over NDJSON', async (t) => {
  const baseOverview: StoreOverview = {
    owner: 'hyperion-cs',
    repo: 'appleseum-store',
    hasToken: true,
    tokenSource: 'db',
    hasDraft: false,
    hasLocalChanges: true,
    pendingUploads: 2,
    draftReleaseId: '2026-12-05-001',
    draftTag: '',
    latestTag: '',
    syncedAt: '2026-12-05T10:00:00Z',
    releaseNotes: '',
    diff: { added: [], removed: [], tagsUpdated: [], appsUpdated: [] },
    index: null,
    draftVersionPaths: [],
  }
  const pushedOverview: StoreOverview = {
    ...structuredClone(baseOverview),
    hasDraft: true,
    hasLocalChanges: false,
    pendingUploads: 0,
    draftTag: '2026-12-05-001',
  }

  t.mock.method(globalThis, 'fetch', async (path: string, init?: RequestInit) => {
    const method = init?.method ?? 'GET'
    if (method === 'GET' && path === '/api/store-admin/stores') {
      const body: StoreList = {
        defRepo: 'hyperion-cs/appleseum-store',
        stores: [
          {
            owner: 'hyperion-cs',
            repo: 'appleseum-store',
            id: 'hyperion-cs/appleseum-store',
            hasToken: true,
            tokenSource: 'db',
            releaseId: '2026-12-05-001',
            hasDraft: false,
            hasLocalChanges: true,
            pendingUploads: 2,
            syncedAt: '2026-12-05T10:00:00Z',
          },
        ],
      }
      return Response.json(body)
    }
    if (method === 'GET' && path === '/api/store-admin/stores/hyperion-cs/appleseum-store') {
      return Response.json(baseOverview)
    }
    if (method === 'POST' && path === '/api/store-admin/stores/hyperion-cs/appleseum-store/push') {
      const lines = [
        JSON.stringify({ stage: 'syncing', progress: 0 }),
        JSON.stringify({
          stage: 'uploading',
          progress: 45,
          sent: 4_500,
          total: 10_000,
          fileIndex: 1,
          fileCount: 2,
        }),
        JSON.stringify({ stage: 'updating', progress: 0 }),
        JSON.stringify({ stage: 'done', progress: 100, overview: pushedOverview }),
      ].join('\n')
      const stream = new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(new TextEncoder().encode(lines + '\n'))
          controller.close()
        },
      })
      return new Response(stream, {
        status: 200,
        headers: { 'content-type': 'application/x-ndjson; charset=utf-8' },
      })
    }
    throw new Error(`Unexpected fetch: ${method} ${path}`)
  })

  const scope = effectScope()
  t.after(() => scope.stop())
  const errorCode = ref('')
  const store = scope.run(() => useStoreAdmin(errorCode))!
  await store.loadStores()

  const seen: StoreIpaProgress[] = []
  scope.run(() => {
    watch(
      store.pushProgress,
      (val) => {
        if (!val) return
        const prev = seen.at(-1)
        if (prev && prev.stage === val.stage && prev.percent === val.percent) return
        seen.push({ ...val })
      },
      { flush: 'sync' },
    )
  })

  const result = await store.pushDraft()
  assert.equal(result?.hasDraft, true)
  assert.equal(result?.hasLocalChanges, false)
  assert.equal(store.pushProgress.value, null)
  assert.deepEqual(
    seen.map((s) => s.stage),
    ['syncing', 'uploading', 'updating'],
  )
  const uploading = seen.find((s) => s.stage === 'uploading')
  assert.equal(uploading?.percent, 45)
  assert.equal(uploading?.sent, 4_500)
  assert.equal(uploading?.total, 10_000)
  assert.equal(uploading?.fileIndex, 1)
  assert.equal(uploading?.fileCount, 2)
})

test('useStoreAddBatch checks multiple IPAs sequentially, detects batch duplicates, and submits valid items', async (t) => {
  const baseOverview: StoreOverview = {
    owner: 'hyperion-cs',
    repo: 'appleseum-store',
    hasToken: true,
    tokenSource: 'db',
    hasDraft: false,
    hasLocalChanges: true,
    pendingUploads: 0,
    draftReleaseId: '2026-12-05-001',
    draftTag: '',
    latestTag: '',
    syncedAt: '2026-12-05T10:00:00Z',
    releaseNotes: '',
    diff: { added: [], removed: [], tagsUpdated: [], appsUpdated: [] },
    index: null,
    draftVersionPaths: [],
  }

  const checkByHeader = new Map<string, StoreCheckResult>([
    [
      'alpha.ipa',
      {
        valid: true,
        bundleId: 'com.example.alpha',
        appId: 101,
        name: 'Alpha',
        artistName: 'Maker',
        version: '1.0',
        build: '10',
        minOs: '15.0',
        releasedAt: '2024-11-18T14:25:00Z',
        cdHash: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
        size: 1_000,
        errors: [],
        warnings: [],
        duplicateKind: '',
        needsRepack: false,
      },
    ],
    [
      'alpha-copy.ipa',
      {
        valid: true,
        bundleId: 'com.example.alpha',
        appId: 101,
        name: 'Alpha',
        artistName: 'Maker',
        version: '1.0',
        build: '10',
        minOs: '15.0',
        releasedAt: '2024-11-18T14:25:00Z',
        cdHash: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
        size: 1_000,
        errors: [],
        warnings: [],
        duplicateKind: '',
        needsRepack: false,
      },
    ],
    [
      'alpha-variant.ipa',
      {
        valid: true,
        bundleId: 'com.example.alpha',
        appId: 101,
        name: 'Alpha',
        artistName: 'Maker',
        version: '1.0',
        build: '10',
        minOs: '15.0',
        releasedAt: '2024-11-18T14:25:00Z',
        cdHash: 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
        size: 1_100,
        errors: [],
        warnings: [],
        duplicateKind: '',
        needsRepack: false,
      },
    ],
    [
      'fail-add.ipa',
      {
        valid: true,
        bundleId: 'com.example.fail',
        appId: 102,
        name: 'FailApp',
        artistName: 'Maker',
        version: '2.0',
        build: '20',
        minOs: '15.0',
        releasedAt: '2024-11-18T14:25:00Z',
        cdHash: 'cccccccccccccccccccccccccccccccccccccccc',
        size: 1_200,
        errors: [],
        warnings: [],
        duplicateKind: '',
        needsRepack: false,
      },
    ],
  ])

  const addUrls: string[] = []
  t.mock.method(globalThis, 'fetch', async (path: string, init?: RequestInit) => {
    const method = init?.method ?? 'GET'
    const headers = init?.headers as Record<string, string> | undefined
    const disp = headers?.['content-disposition'] ?? headers?.['Content-Disposition'] ?? ''
    if (
      method === 'POST' &&
      path.startsWith('/api/store-admin/stores/hyperion-cs/appleseum-store/check/upload')
    ) {
      for (const [name, res] of checkByHeader) {
        if (disp.includes(name)) return Response.json(res)
      }
      throw new Error(`Unexpected check file: ${disp}`)
    }
    if (
      method === 'POST' &&
      path.startsWith('/api/store-admin/stores/hyperion-cs/appleseum-store/add/upload')
    ) {
      addUrls.push(path)
      if (disp.includes('fail-add.ipa')) {
        return Response.json({ code: 'invalid_package' }, { status: 400 })
      }
      return Response.json({
        ...baseOverview,
        pendingUploads: addUrls.length,
      })
    }
    throw new Error(`Unexpected fetch: ${method} ${path}`)
  })

  const scope = effectScope()
  t.after(() => scope.stop())
  const tagIdExisting = '22222222-2222-4222-8222-222222222222'
  const tagIdSecond = '33333333-3333-4333-8333-333333333333'
  const existingApps: App[] = [
    {
      bundleId: 'com.example.alpha',
      appId: 101,
      name: 'Alpha',
      artistName: 'Maker',
      artistId: 0,
      icon: '',
      tags: [tagIdExisting],
      aliases: [],
      versions: [],
    },
  ]
  const overviews: StoreOverview[] = []
  const batch = scope.run(() =>
    useStoreAddBatch({
      owner: () => 'hyperion-cs',
      repo: () => 'appleseum-store',
      apps: () => existingApps,
      onOverview: (next) => overviews.push(next),
    }),
  )!

  batch.enqueueFiles([
    new File(['x'], 'readme.txt'),
    new File(['a1'], 'alpha.ipa'),
    new File(['a2'], 'alpha-copy.ipa'),
    new File(['a3'], 'alpha-variant.ipa'),
    new File(['f1'], 'fail-add.ipa'),
  ])
  await batch.whenChecked()

  assert.equal(batch.items.value.length, 4)
  assert.equal(batch.items.value[0]?.status, 'valid')
  assert.deepEqual(batch.items.value[0]?.tagIds, [tagIdExisting])
  assert.equal(batch.items.value[1]?.status, 'invalid')
  assert.equal(batch.items.value[1]?.batchDuplicateKind, 'cd_hash')
  assert.equal(batch.items.value[2]?.status, 'duplicate_version')
  assert.equal(batch.items.value[2]?.batchDuplicateKind, 'version')
  assert.equal(batch.items.value[3]?.status, 'valid')

  // Removing alpha-copy.ipa and confirming allowSameVersion on alpha-variant.ipa makes it valid.
  batch.removeItems([batch.items.value[1]!.key])
  assert.equal(batch.items.value.length, 3)
  batch.toggleAllowSameVersion(batch.items.value[1]!.key)
  assert.equal(batch.items.value[1]?.status, 'valid')
  assert.equal(batch.validCount.value, 3)

  batch.setItemTags(batch.items.value[0]!.key, [tagIdExisting, tagIdSecond])
  assert.deepEqual(batch.items.value[1]?.tagIds, [tagIdExisting, tagIdSecond])
  batch.setItemTags(batch.items.value[2]!.key, [tagIdSecond])

  const summary = await batch.submitAll()
  assert.equal(summary.addedCount, 2)
  assert.equal(summary.failedCount, 1)
  assert.equal(overviews.length, 2)
  assert.equal(batch.items.value[0]?.status, 'added')
  assert.equal(batch.items.value[1]?.status, 'added')
  assert.equal(batch.items.value[2]?.status, 'add_failed')
  assert.equal(batch.items.value[2]?.errorCode, 'invalid_package')

  assert.equal(
    addUrls[0]?.includes(`tagIds=${encodeURIComponent(`${tagIdExisting},${tagIdSecond}`)}`),
    true,
  )
  assert.equal(
    addUrls[1]?.includes(`tagIds=${encodeURIComponent(`${tagIdExisting},${tagIdSecond}`)}`),
    true,
  )
  assert.equal(addUrls[1]?.includes('allowSameVersion=1'), true)
  assert.equal(addUrls[2]?.includes(`tagIds=${tagIdSecond}`), true)
})

test('useStoreAddBatch keeps hadServerVersionDuplicate sticky across allowSameVersion toggles', async (t) => {
  const seenChecks: boolean[] = []
  t.mock.method(globalThis, 'fetch', async (path: string, init?: RequestInit) => {
    if ((init?.method ?? 'GET') === 'POST' && path.includes('/check/upload')) {
      const allowSame = path.includes('allowSameVersion=1')
      seenChecks.push(allowSame)
      return Response.json({
        valid: allowSame,
        bundleId: 'com.example.dup',
        appId: 500,
        name: 'DupApp',
        artistName: 'Maker',
        developerUrl: '',
        version: '1.0',
        build: '10',
        minOs: '15.0',
        releasedAt: '2024-11-18T14:25:00Z',
        cdHash: 'eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee',
        size: 1_000,
        errors: allowSame ? [] : ['duplicate version'],
        warnings: [],
        duplicateKind: allowSame ? '' : 'version',
        needsRepack: false,
      } satisfies StoreCheckResult)
    }
    throw new Error(`Unexpected fetch: ${init?.method ?? 'GET'} ${path}`)
  })

  const scope = effectScope()
  t.after(() => scope.stop())
  const batch = scope.run(() =>
    useStoreAddBatch({
      owner: () => 'hyperion-cs',
      repo: () => 'appleseum-store',
      apps: () => [],
      onOverview: () => {},
    }),
  )!

  batch.enqueueFiles([new File(['dup'], 'dup.ipa')])
  await batch.whenChecked()
  const key = batch.items.value[0]!.key
  assert.equal(batch.items.value[0]?.status, 'duplicate_version')
  assert.equal(batch.items.value[0]?.hadServerVersionDuplicate, true)

  batch.toggleAllowSameVersion(key)
  await batch.whenChecked()
  assert.equal(batch.items.value[0]?.status, 'valid')
  assert.equal(batch.items.value[0]?.hadServerVersionDuplicate, true)

  batch.toggleAllowSameVersion(key)
  await batch.whenChecked()
  assert.equal(batch.items.value[0]?.status, 'duplicate_version')
  assert.deepEqual(seenChecks, [false, true, false])
})
