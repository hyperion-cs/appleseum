import './httpEnvironment.ts'
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { setImmediate } from 'node:timers/promises'
import { h, nextTick, ref } from 'vue'
import { useHostings } from '../src/composables/useHostings.ts'
import { canStartWithoutPrepare, tryStartHosting } from '../src/composables/useHostingDialog.ts'
import type { Hosting, HostingPreflight, State } from '../src/api/types.ts'
import { createTestRenderer, loadSetup } from './sfc.ts'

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

test('HostingDialog keeps WebRTC preparation alive across state polls with identical hosting fields', async (t) => {
  const prevNavigator = Object.getOwnPropertyDescriptor(globalThis, 'navigator')
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    value: {
      userAgent:
        'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1',
      maxTouchPoints: 5,
    },
  })
  t.after(() => {
    if (prevNavigator) Object.defineProperty(globalThis, 'navigator', prevNavigator)
    else Reflect.deleteProperty(globalThis, 'navigator')
  })

  const makeHosting = (): Hosting => ({
    cursor: '',
    owner: '',
    targetDsid: '',
    targetAccount: '',
    autoStop: true,
    createdAt: '2026-12-25T00:00:00Z',
    name: 'App',
    icon: '',
    id: '01900000-0000-7000-8000-000000000010',
    url: 'itms-services://?action=download-manifest&url=https%3A%2F%2F7f000001.nip.io%3A8443%2Fmanifests%2F01900000-0000-7000-8000-000000000010.plist',
    qrUrl: '',
    resolveWebrtc: true,
    count: 1,
    items: [],
  })

  const hostingGetUrls: string[] = []
  t.mock.method(globalThis, 'fetch', async (input: RequestInfo | URL) => {
    hostingGetUrls.push(input instanceof Request ? input.url : String(input))
    return Response.json(makeHosting())
  })

  const signals: AbortSignal[] = []
  let closeCalls = 0
  let resolvePeer!: (value: { url: string; close: () => void } | null) => void
  const HostingDialog = loadSetup('views/HostingDialog.vue', {
    '../platform/webrtcHost.ts': {
      resolveWebrtcHosting: (_id: string, signal: AbortSignal) => {
        signals.push(signal)
        return new Promise((resolve) => {
          resolvePeer = resolve
        })
      },
    },
  })

  const makeState = (hostingCount: number) => ({ mode: { service: false }, hostingCount }) as State

  const state = ref(makeState(1))
  const hosting = makeHosting()
  const initialPreflight = { items: [], keys: [], currentAccountUserHex: '' } as HostingPreflight

  const renderer = createTestRenderer()
  const dialogApp = renderer.createApp({
    setup() {
      return () => h(HostingDialog, { hosting, initialPreflight, state: state.value })
    },
  })
  let mounted = true
  dialogApp.mount({})
  t.after(() => {
    if (mounted) dialogApp.unmount()
  })

  await nextTick()
  assert.equal(signals.length, 1)
  assert.equal(signals[0]!.aborted, false)

  // Simulate state poll -> GET /api/hostings/{id} -> syncHosting with a new object holding identical fields.
  state.value = makeState(2)
  await nextTick()
  await setImmediate()
  await nextTick()
  assert.equal(hostingGetUrls.length, 1)
  assert.ok(hostingGetUrls[0]!.endsWith(`/api/hostings/${hosting.id}`))
  assert.equal(signals.length, 1)
  assert.equal(signals[0]!.aborted, false)

  resolvePeer({
    url: 'itms-services://?action=download-manifest&url=https%3A%2F%2F12345678-1234-4123-8123-123456789abc.local%3A8443%2Fmanifests%2F01900000-0000-7000-8000-000000000010.plist',
    close: () => {
      closeCalls++
    },
  })
  await setImmediate()
  await nextTick()
  assert.equal(closeCalls, 0)

  // Another state poll after resolution must not close the active peer or restart preparation.
  state.value = makeState(3)
  await nextTick()
  await setImmediate()
  await nextTick()
  assert.equal(hostingGetUrls.length, 2)
  assert.ok(hostingGetUrls[1]!.endsWith(`/api/hostings/${hosting.id}`))
  assert.equal(signals.length, 1)
  assert.equal(closeCalls, 0)

  dialogApp.unmount()
  mounted = false
  assert.equal(closeCalls, 1)
})
