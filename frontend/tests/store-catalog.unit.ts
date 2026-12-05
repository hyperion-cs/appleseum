import './httpEnvironment.ts'
import { test, type TestContext } from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate } from 'node:timers/promises'
import { effectScope, ref } from 'vue'
import { useStoreCatalog } from '../src/composables/useStoreCatalog.ts'
import type { State, StoreSourceInfo } from '../src/api/types.ts'

const defStoreId = 'hyperion-cs/appleseum-store'

function storeInfo(overrides: Partial<StoreSourceInfo> = {}): StoreSourceInfo {
  return {
    id: defStoreId,
    name: 'Appleseum Store',
    description: '',
    homepage: '',
    releaseId: '',
    syncedAt: '',
    syncing: false,
    error: '',
    appCount: 0,
    ...overrides,
  }
}

function storeCatalog(t: TestContext) {
  const requests: Array<{ path: string; finish: (body: unknown) => void }> = []
  t.mock.method(globalThis, 'fetch', (path: string) => {
    const entry = {
      path,
      finish: (_body: unknown) => {},
    }
    requests.push(entry)
    return new Promise<Response>((resolve) => {
      entry.finish = (body) => resolve(Response.json(body))
    })
  })
  const priorWindow = Object.getOwnPropertyDescriptor(globalThis, 'window')
  const priorStorage = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'window', {
    configurable: true,
    value: { matchMedia: () => ({ matches: false }) },
  })
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: { getItem: () => null, setItem: () => {} },
  })
  t.after(() => {
    for (const [key, prior] of [
      ['window', priorWindow],
      ['localStorage', priorStorage],
    ] as const) {
      if (prior) Object.defineProperty(globalThis, key, prior)
      else Reflect.deleteProperty(globalThis, key)
    }
  })

  const state = ref({
    tables: {},
    downloadsActive: false,
    mode: { public: false, sharedLibrary: false, service: false },
    catalog: { status: 'ready' },
  } as State)
  const context = { state, error: ref(''), active: ref(true) }
  const scope = effectScope()
  t.after(() => scope.stop())
  const store = scope.run(() => useStoreCatalog(context))!
  return { context, requests, store }
}

function nextPending(
  requests: Array<{ path: string; finish: (body: unknown) => void }>,
  prefix: string,
) {
  const index = requests.findIndex((item) => item.path.startsWith(prefix))
  assert.notEqual(index, -1, `expected pending request starting with ${prefix}`)
  return requests.splice(index, 1)[0]!
}

const catalogPage = (id: string) => ({
  total: 1,
  items: [{ id, bundleId: id, name: id, cursor: id, tags: [] }],
  next: false,
  previous: false,
})

test('initial catalog completion clears syncing flag without waiting for page reload', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { requests, store } = storeCatalog(t)

  const initialCatalog = nextPending(requests, '/api/store/catalog')
  const initialStores = nextPending(requests, '/api/store/stores')

  initialStores.finish({
    stores: [storeInfo({ syncing: true })],
    defStore: defStoreId,
  })
  await setImmediate()
  assert.equal(store.selectedStore.value?.syncing, true)

  initialCatalog.finish(catalogPage('app.one'))
  await setImmediate()

  const refreshedStores = nextPending(requests, '/api/store/stores')
  refreshedStores.finish({
    stores: [
      storeInfo({
        releaseId: '2026-12-05-001',
        syncedAt: '2026-12-05T20:00:00Z',
        syncing: false,
        appCount: 1,
      }),
    ],
    defStore: defStoreId,
  })
  await setImmediate()

  assert.equal(store.selectedStore.value?.syncing, false)
  assert.equal(store.rows.value.length, 1)
  assert.equal(requests.length, 0)
})

test('background sync polls store status and reloads catalog when finished', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { requests, store } = storeCatalog(t)

  const initialCatalog = nextPending(requests, '/api/store/catalog')
  const initialStores = nextPending(requests, '/api/store/stores')

  initialStores.finish({
    stores: [
      storeInfo({
        releaseId: '2026-12-04-001',
        syncedAt: '2026-12-04T20:00:00Z',
        syncing: true,
        appCount: 1,
      }),
    ],
    defStore: defStoreId,
  })
  initialCatalog.finish(catalogPage('app.old'))
  await setImmediate()

  const postLoadStores = nextPending(requests, '/api/store/stores')
  postLoadStores.finish({
    stores: [
      storeInfo({
        releaseId: '2026-12-04-001',
        syncedAt: '2026-12-04T20:00:00Z',
        syncing: true,
        appCount: 1,
      }),
    ],
    defStore: defStoreId,
  })
  await setImmediate()
  assert.equal(store.selectedStore.value?.syncing, true)

  t.mock.timers.tick(1_000)
  await setImmediate()

  const polledStores = nextPending(requests, '/api/store/stores')
  polledStores.finish({
    stores: [
      storeInfo({
        releaseId: '2026-12-05-001',
        syncedAt: '2026-12-05T20:00:00Z',
        syncing: false,
        appCount: 1,
      }),
    ],
    defStore: defStoreId,
  })
  await setImmediate()

  assert.equal(store.selectedStore.value?.syncing, false)
  const reloadedCatalog = nextPending(requests, '/api/store/catalog')
  reloadedCatalog.finish(catalogPage('app.new'))
  await setImmediate()

  assert.equal(store.rows.value[0]?.id, 'app.new')
})

test('deactivating the store tab stops sync polling and ignores late responses', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { context, requests, store } = storeCatalog(t)

  const initialCatalog = nextPending(requests, '/api/store/catalog')
  const initialStores = nextPending(requests, '/api/store/stores')

  initialStores.finish({
    stores: [storeInfo({ syncing: true })],
    defStore: defStoreId,
  })
  await setImmediate()

  context.active.value = false
  await setImmediate()

  initialCatalog.finish(catalogPage('app.one'))
  await setImmediate()
  t.mock.timers.tick(5_000)
  await setImmediate()

  assert.equal(store.selectedStore.value?.syncing, true)
  assert.equal(requests.length, 0)
})
