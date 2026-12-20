import './httpEnvironment.ts'
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { setImmediate } from 'node:timers/promises'
import { ref } from 'vue'
import { useHostings } from '../src/composables/useHostings.ts'
import { canStartWithoutPrepare, tryStartHosting } from '../src/composables/useHostingDialog.ts'
import type { HostingPreflight, State } from '../src/api/types.ts'
import { createTestRenderer } from './sfc.ts'

test('unmount discards queued hosting table writes', async (t) => {
  const prior = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: { getItem: () => null },
  })
  t.after(() => {
    if (prior) Object.defineProperty(globalThis, 'localStorage', prior)
    else Reflect.deleteProperty(globalThis, 'localStorage')
  })
  const requests: Array<{ path: string; finish: (value: unknown) => void }> = []
  t.mock.method(
    globalThis,
    'fetch',
    (path: string) =>
      new Promise<Response>((resolve) => {
        requests.push({ path, finish: (value) => resolve(Response.json(value)) })
      }),
  )
  const renderer = createTestRenderer()
  let hostings!: ReturnType<typeof useHostings>
  const app = renderer.createApp({
    setup() {
      hostings = useHostings(
        { state: { tables: {}, hostingCount: 0 } as State, active: false },
        { changed() {}, stopped() {} },
        ref(''),
      )
      return () => null
    },
  })
  app.mount({})
  let mounted = true
  t.after(() => {
    if (mounted) app.unmount()
  })
  hostings.changeSort('name')
  await setImmediate()
  assert.equal(requests[0]?.path, '/api/table-settings/hosting')
  hostings.changeSort('createdAt')
  assert.equal(hostings.direction.value, 'desc')
  app.unmount()
  mounted = false
  requests[0]!.finish({ revision: 1 })
  await setImmediate()
  assert.equal(requests.length, 1)
})

test('canStartWithoutPrepare distinguishes clean targets from blockers and warnings', () => {
  const baseItem = {
    id: '1',
    name: 'App',
    icon: '',
    productId: '',
    bundleName: '',
    canManage: true,
    sinfUserHex: '',
    accountHint: '',
    canUnbind: false,
    signature: 'ok' as const,
    codeSignStatus: 'apple_app_store' as const,
    codeSignIntegrity: 'valid' as const,
    hasProvisioningProfile: false,
    profileType: '' as const,
    profileDeviceCount: 0,
    profileExpired: false,
    certExpired: false,
  }
  const makePreflight = (items: HostingPreflight['items']): HostingPreflight => ({
    items,
    keys: [],
    currentAccountUserHex: '',
  })
  assert.equal(
    canStartWithoutPrepare(makePreflight([{ ...baseItem, fairPlay: 'open' }]), null),
    true,
  )
  assert.equal(
    canStartWithoutPrepare(makePreflight([{ ...baseItem, fairPlay: 'portable' }]), null),
    false,
  )
  assert.equal(
    canStartWithoutPrepare(makePreflight([{ ...baseItem, fairPlay: 'portable' }]), {
      value: 'key:1',
      label: 'A',
      userHex: 'aa',
      dsid: '1',
      hint: 'A',
    }),
    true,
  )
  assert.equal(
    canStartWithoutPrepare(makePreflight([{ ...baseItem, fairPlay: 'bound', sinfUserHex: 'AA' }]), {
      value: 'current:aa',
      label: 'A',
      userHex: 'aa',
      dsid: '',
      hint: 'A',
    }),
    true,
  )
  assert.equal(
    canStartWithoutPrepare(makePreflight([{ ...baseItem, fairPlay: 'bound', sinfUserHex: 'bb' }]), {
      value: 'current:aa',
      label: 'A',
      userHex: 'aa',
      dsid: '',
      hint: 'A',
    }),
    false,
  )
  assert.equal(
    canStartWithoutPrepare(
      makePreflight([{ ...baseItem, fairPlay: 'open', signature: 'warning' }]),
      null,
    ),
    false,
  )
})

test('tryStartHosting returns null on prepare issues and posts default target when clean', async (t) => {
  const calls: Array<{ url: string; body: unknown }> = []
  t.mock.method(globalThis, 'fetch', async (url: string, init?: RequestInit) => {
    calls.push({ url, body: init?.body ? JSON.parse(String(init.body)) : null })
    return Response.json({ id: 'h1', targetDsid: '1', autoStop: true }, { status: 201 })
  })
  const baseItem: HostingPreflight['items'][number] = {
    id: '01900000-0000-7000-8000-000000000001',
    name: 'App',
    icon: '',
    productId: '',
    bundleName: '',
    canManage: true,
    fairPlay: 'portable',
    sinfUserHex: '',
    accountHint: '',
    canUnbind: false,
    signature: 'ok',
    codeSignStatus: 'apple_app_store',
    codeSignIntegrity: 'valid',
    hasProvisioningProfile: false,
    profileType: '',
    profileDeviceCount: 0,
    profileExpired: false,
    certExpired: false,
  }
  const sel = { ids: [baseItem.id], filter: null }

  const blocked = await tryStartHosting(sel, {
    items: [baseItem],
    keys: [],
    currentAccountUserHex: '',
  })
  assert.equal(blocked, null)
  assert.equal(calls.length, 0)

  const started = await tryStartHosting(sel, {
    items: [baseItem],
    keys: [
      {
        dsid: '1',
        label: 'a@example.test',
        userHex: 'aa',
        keyIds: [5],
        source: 'auto',
        current: true,
        updatedAt: '2026-10-25T10:00:00Z',
      },
    ],
    currentAccountUserHex: 'aa',
  })
  assert.equal(started?.id, 'h1')
  assert.deepEqual(calls[0], {
    url: '/api/hostings',
    body: {
      ids: [baseItem.id],
      filter: null,
      targetDsid: '1',
      autoStop: true,
      replaceId: '',
    },
  })
})
