import { readFileSync } from 'node:fs'
import { test as base, expect, type Page } from '@playwright/test'
import type {
  CatalogItem,
  DeviceExport,
  DeviceIdsRequest,
  DeviceImportRequest,
  DeviceSummary,
  DrmKeyExport,
  DrmKeyImportRequest,
  DrmKeySummary,
  InstallationProgress,
  LibraryItem,
  LibrarySelectionResult,
  PackageDetails,
  Selection,
  HostingPreflight,
  State,
} from '../src/api/types'

// A test changes only the parts of the state it is about.
export type StateOverrides = Partial<Omit<State, 'mode' | 'auth' | 'catalog'>> & {
  mode?: Partial<State['mode']>
  auth?: Partial<State['auth']>
  catalog?: Partial<State['catalog']>
}

// Every page must finish its test without uncaught errors.
export const test = base.extend({
  page: async ({ page }, use) => {
    await use(page)
    expect(await page.pageErrors()).toEqual([])
  },
})
export { expect }

export const devicePlatform = { model: 'MacBookPro18,1', osVersion: '26.5' }

// The API sends its own projection of applekit's platform lists.
export const deviceModels = JSON.parse(
  readFileSync(new URL('../../applekit/assets/device-models.json', import.meta.url), 'utf8'),
).map(({ id, name, minOS, maxOS }: { id: string; name: string; minOS: number; maxOS: number }) => ({
  id,
  name,
  minOs: minOS,
  maxOs: maxOS,
}))

export const deviceVersions = JSON.parse(
  readFileSync(new URL('../../applekit/assets/macos-versions.json', import.meta.url), 'utf8'),
).map(({ version }: { version: string }) => ({ version }))

export const account = {
  email: 'example@example.test',
  name: 'Example',
  id: '12345',
  country: 'RU',
  storefront: '143469',
  signedInAt: '',
}

export const catalog: CatalogItem[] = [
  {
    id: '1001',
    name: 'Example App',
    delisted: false,
    inLibrary: false,
    size: 123_000_000,
    icon: '',
    purchasedAt: '',
  },
  {
    id: '1002',
    name: 'Delisted App',
    delisted: true,
    inLibrary: false,
    size: null,
    icon: '',
    purchasedAt: '',
  },
]

export async function fakeApi(
  page: Page,
  signedIn = true,
  debug = false,
  downloaded = false,
  admin = false,
  purchaseRejected = false,
  catalogSection: 'appstore' | 'store' | null = 'appstore',
) {
  if (catalogSection !== null) {
    await page.addInitScript((sec) => {
      if (localStorage.getItem('appleseum.catalogSection') === null) {
        localStorage.setItem('appleseum.catalogSection', sec)
      }
    }, catalogSection)
  }
  const apps = catalog.map((app) => ({ ...app, inLibrary: downloaded && app.id === '1001' }))
  let preferences = { language: 'ru', theme: 'dark', revision: 1 }
  let catalogCached = true
  let signed = signedIn,
    logins = 0,
    signedInAt = ''
  let activeHosting: {
    id: string
    url: string
    qrUrl: string
    count: number
    icon: string
    targetDsid?: string
    targetAccount?: string
    autoStop?: boolean
    items?: Array<{
      id: string
      name: string
      icon: string
      productId: string
      bundleName: string
      bundleIcon: string
      version: string
      minimumOs: string
      releasedAt: string
    }>
  } | null = null
  let drmKeys: DrmKeySummary[] = [
    {
      dsid: account.id,
      label: account.email,
      userHex: '12345678',
      keyIds: [5],
      source: 'auto',
      current: true,
      updatedAt: '2026-10-25T10:00:00Z',
    },
  ]
  let deviceSeq = 1
  const modelNameOf = (id: string) =>
    deviceModels.find((item: { id: string; name: string }) => item.id === id)?.name ?? id
  let virtualDevices: DeviceSummary[] = [
    {
      id: '00000000-0000-4000-8000-000000000001',
      deviceId: '00000000-0000-4000-8000-000000000001',
      guid: '000000000000',
      serialNumber: 'G8W9K2M4P7',
      machineName: 'Orpheseum',
      defMachineName: 'Orpheseum',
      modelName: modelNameOf(devicePlatform.model),
      settings: { ...devicePlatform, locale: 'en-US', timeZone: 'UTC' },
      updatedAt: '2026-10-25T10:00:00Z',
      current: true,
      modelLocked: signed,
      canRename: signed,
      provisioning: signed ? 'full' : 'none',
    },
  ]
  const overrides: StateOverrides = {}
  const tables: State['tables'] = {
    hosting: { value: { sort: 'createdAt', direction: 'desc' }, revision: 1 },
    catalog: { value: { sort: 'name', direction: 'asc', delisted: true }, revision: 1 },
    store: { value: { sort: 'name', direction: 'asc' }, revision: 1 },
    library: { value: { sort: 'name', direction: 'asc', mine: true }, revision: 1 },
  }
  await page.route('**/api/**', async (route) => {
    const request = route.request(),
      url = new URL(request.url()),
      path = url.pathname
    if (path === '/api/state') {
      const { mode, auth, catalog: catalogState, ...rest } = overrides
      await route.fulfill({
        json: {
          csrf: 'test-token',
          mode: {
            public: false,
            reverseProxy: false,
            sharedLibrary: false,
            service: false,
            admin,
            storeAdmin: false,
            debug,
            ish: false,
            ...mode,
          },
          account: signed ? { ...account, signedInAt } : null,
          auth: { state: 'ready', busy: false, error: '', ...auth },
          catalog: {
            status: signed ? (purchaseRejected ? 'failed' : 'ready') : 'idle',
            progress: 0,
            error: purchaseRejected ? 'purchase_history_authentication_required' : '',
            cached: catalogCached,
            ...catalogState,
          },
          downloadsActive: false,
          hostingCount: activeHosting ? 1 : 0,
          tables,
          preferences,
          ...rest,
        } satisfies State,
      })
      return
    }
    if (path === '/api/debug/info') {
      await route.fulfill({
        json: {
          executable: '/fixture/appleseum',
          arguments: [],
          startedAt: '2026-11-05T00:00:00Z',
          uptimeSeconds: 60,
          version: 'fixture',
          runtime: 'fixture',
          goroutines: 5,
          heapBytes: 1_234,
          capacity: 1_000,
        },
      })
      return
    }
    if (path === '/api/profile') {
      await route.fulfill({
        json: {
          catalogApps: 2,
          delistedApps: 1,
          signedInAt: '',
          passwordSaved: true,
          drm: {
            status: 'ready',
            error: '',
            userHex: '12345678',
            keyIds: [5],
            updatedAt: '2026-10-25T10:00:00Z',
          },
        },
      })
      return
    }
    if (path === '/api/drm-keys' && request.method() === 'GET') {
      await route.fulfill({ json: { items: drmKeys } })
      return
    }
    if (path === '/api/drm-keys/retry' && request.method() === 'POST') {
      await route.fulfill({ status: 202 })
      return
    }
    if (path === '/api/drm-keys/import' && request.method() === 'POST') {
      const req = request.postDataJSON() as DrmKeyImportRequest
      const raw = (req.data ?? '').trim()
      const doc = JSON.parse(
        raw.startsWith('{') ? raw : Buffer.from(raw, 'base64').toString('utf8'),
      )
      const item: DrmKeySummary = {
        dsid: String(doc.dsid),
        label: req.label || doc.label || '',
        userHex: String(doc.user).replace(/^0x/i, '').toLowerCase(),
        keyIds: (doc.keys as Array<{ id: number }>).map((k) => Number(k.id)),
        source: 'imported',
        current: String(doc.dsid) === account.id,
        updatedAt: '2026-10-25T10:00:00Z',
      }
      drmKeys = [item, ...drmKeys.filter((k) => k.dsid !== item.dsid)]
      await route.fulfill({ json: item })
      return
    }
    if (request.method() === 'POST' && /^\/api\/drm-keys\/[^/]+\/export$/.test(path)) {
      const dsid = path.split('/')[3]!
      const entry = drmKeys.find((k) => k.dsid === dsid)
      if (!entry) {
        await route.fulfill({ status: 404, json: { code: 'not_found' } })
        return
      }
      const doc = {
        v: 1,
        dsid: entry.dsid,
        user: entry.userHex,
        keys: entry.keyIds.map((id) => ({ id, key: '00112233445566778899aabbccddeeff' })),
        ...(entry.label ? { label: entry.label } : {}),
      }
      await route.fulfill({
        json: {
          token: Buffer.from(JSON.stringify(doc)).toString('base64'),
          json: JSON.stringify(doc, null, 2) + '\n',
          filename: `appleseum-drm-key-${entry.dsid}.json`,
        } satisfies DrmKeyExport,
      })
      return
    }
    if (request.method() === 'DELETE' && /^\/api\/drm-keys\/[^/]+$/.test(path)) {
      const dsid = path.split('/')[3]!
      drmKeys = drmKeys.filter((k) => k.dsid !== dsid)
      await route.fulfill({ status: 204 })
      return
    }
    if (path === '/api/admin/devices' && request.method() === 'GET') {
      await route.fulfill({
        json: {
          items: virtualDevices,
          models: deviceModels,
          osVersions: deviceVersions,
        },
      })
      return
    }
    if (path === '/api/admin/devices' && request.method() === 'POST') {
      deviceSeq += 1
      const id = `00000000-0000-4000-8000-${String(deviceSeq).padStart(12, '0')}`
      const created: DeviceSummary = {
        id,
        deviceId: id.toUpperCase(),
        guid: id.replaceAll('-', '').slice(0, 12).toUpperCase(),
        serialNumber: 'H2K4M6P8R9',
        machineName: 'Aureseum',
        defMachineName: 'Aureseum',
        modelName: modelNameOf(devicePlatform.model),
        settings: { ...devicePlatform, locale: 'en-US', timeZone: 'UTC' },
        updatedAt: '2026-10-25T10:05:00Z',
        current: false,
        modelLocked: false,
        canRename: false,
        provisioning: 'none',
      }
      virtualDevices = [created, ...virtualDevices]
      await route.fulfill({ status: 201, json: created })
      return
    }
    if (path === '/api/admin/devices/import' && request.method() === 'POST') {
      const req = request.postDataJSON() as DeviceImportRequest
      const raw = (req.data ?? '').trim()
      let doc: {
        v?: number
        uuid?: string
        localUser?: string
        settings?: DeviceSummary['settings']
        devices?: Array<{ uuid: string; localUser: string; settings: DeviceSummary['settings'] }>
      }
      try {
        const jsonText = raw.startsWith('{')
          ? raw
          : Buffer.from(raw.replaceAll(/\s+/g, ''), 'base64').toString('utf8')
        doc = JSON.parse(jsonText)
      } catch {
        await route.fulfill({ status: 400, json: { code: 'invalid_device_data' } })
        return
      }
      const list =
        doc.devices ??
        (doc.uuid
          ? [{ uuid: doc.uuid, localUser: doc.localUser ?? 'user', settings: doc.settings! }]
          : null)
      if (doc.v !== 1 || !list?.length) {
        await route.fulfill({ status: 400, json: { code: 'invalid_device_data' } })
        return
      }
      const imported: DeviceSummary[] = []
      for (const entry of list) {
        const uuid = entry.uuid.toUpperCase()
        const existing = virtualDevices.find((item) => item.deviceId.toUpperCase() === uuid)
        if (existing) {
          existing.settings = { ...entry.settings }
          existing.modelName = modelNameOf(entry.settings.model)
          existing.updatedAt = '2026-10-25T10:06:00Z'
          imported.push(existing)
        } else {
          deviceSeq += 1
          const item: DeviceSummary = {
            id: `00000000-0000-4000-8000-${String(deviceSeq).padStart(12, '0')}`,
            deviceId: uuid,
            guid: uuid.replaceAll('-', '').slice(0, 12).toUpperCase(),
            serialNumber: 'J3L5N7Q9S2',
            machineName: 'Imported Mac',
            defMachineName: 'Imported Mac',
            modelName: modelNameOf(entry.settings.model),
            settings: { ...entry.settings },
            updatedAt: '2026-10-25T10:06:00Z',
            current: false,
            modelLocked: false,
            canRename: false,
            provisioning: 'none',
          }
          virtualDevices = [item, ...virtualDevices]
          imported.push(item)
        }
      }
      await route.fulfill({ json: { items: imported } })
      return
    }
    if (path === '/api/admin/devices/export' && request.method() === 'POST') {
      const req = request.postDataJSON() as DeviceIdsRequest
      const matched = virtualDevices.filter((item) => req.ids.includes(item.id))
      if (!matched.length) {
        await route.fulfill({ status: 400, json: { code: 'invalid_device_data' } })
        return
      }
      if (matched.length === 1) {
        const d = matched[0]!
        const doc = { v: 1, uuid: d.deviceId, localUser: 'appleseum', settings: d.settings }
        await route.fulfill({
          json: {
            token: Buffer.from(JSON.stringify(doc)).toString('base64'),
            json: JSON.stringify(doc, null, 2) + '\n',
            filename: `appleseum-device-${d.guid}.json`,
            count: 1,
          } satisfies DeviceExport,
        })
        return
      }
      const bundle = {
        v: 1,
        devices: matched.map((d) => ({
          uuid: d.deviceId,
          localUser: 'appleseum',
          settings: d.settings,
        })),
      }
      await route.fulfill({
        json: {
          token: '',
          json: JSON.stringify(bundle, null, 2) + '\n',
          filename: `appleseum-devices-${matched.length}.json`,
          count: matched.length,
        } satisfies DeviceExport,
      })
      return
    }
    if (path === '/api/admin/devices/delete' && request.method() === 'POST') {
      const req = request.postDataJSON() as DeviceIdsRequest
      const targets = virtualDevices.filter((item) => req.ids.includes(item.id))
      if (targets.some((item) => item.current)) {
        await route.fulfill({ status: 409, json: { code: 'device_in_use' } })
        return
      }
      virtualDevices = virtualDevices.filter((item) => !req.ids.includes(item.id))
      await route.fulfill({ status: 204 })
      return
    }
    if (request.method() === 'PUT' && /^\/api\/admin\/devices\/[^/]+$/.test(path)) {
      const id = path.split('/').at(-1)!
      const target = virtualDevices.find((item) => item.id === id)
      if (!target) {
        await route.fulfill({ status: 404, json: { code: 'not_found' } })
        return
      }
      const next = request.postDataJSON() as DeviceSummary['settings']
      if (target.modelLocked && target.settings.model !== next.model) {
        await route.fulfill({ status: 400, json: { code: 'invalid_device_settings' } })
        return
      }
      if (target.settings.model !== next.model) {
        target.modelName = modelNameOf(next.model)
      }
      target.settings = { ...next }
      target.updatedAt = '2026-10-25T10:07:00Z'
      await route.fulfill({ json: target })
      return
    }
    if (request.method() === 'POST' && /^\/api\/admin\/devices\/[^/]+\/activate$/.test(path)) {
      const id = path.split('/')[4]!
      const target = virtualDevices.find((item) => item.id === id)
      if (!target) {
        await route.fulfill({ status: 404, json: { code: 'not_found' } })
        return
      }
      for (const item of virtualDevices) item.current = item.id === id
      target.updatedAt = '2026-10-25T10:08:00Z'
      signed = false
      await route.fulfill({ json: target })
      return
    }
    if (path === '/api/preferences') {
      preferences = { ...request.postDataJSON(), revision: preferences.revision + 1 }
      await route.fulfill({ json: preferences })
      return
    }
    if (path.startsWith('/api/table-settings/')) {
      const resource = path.split('/').at(-1) as keyof typeof tables
      const saved = tables as unknown as Record<string, { value: unknown; revision: number }>
      saved[resource] = { value: request.postDataJSON(), revision: tables[resource].revision + 1 }
      await route.fulfill({ json: tables[resource] })
      return
    }
    if (path === '/api/logout') {
      signed = false
      await route.fulfill({ status: 204 })
      return
    }
    if (path === '/api/login') {
      logins++
      await new Promise((resolve) => setTimeout(resolve, 350))
      if (logins === 1) {
        await route.fulfill({ status: 401, json: { code: 'two_factor_required' } })
      } else {
        signed = true
        await route.fulfill({ json: account })
      }
      return
    }
    if (path === '/api/catalog') {
      if (route.request().method() === 'DELETE') {
        catalogCached = false
        await route.fulfill({ status: 204 })
        return
      }
      await route.fulfill({
        json: {
          items: catalogCached ? apps : [],
          total: catalogCached ? apps.length : 0,
          next: false,
          previous: false,
        },
      })
      return
    }
    if (path === '/api/library') {
      await route.fulfill({
        json: {
          items: [
            {
              id: '01900000-0000-7000-8000-000000000001',
              appId: '1001',
              name: 'Example App',
              status: 'done',
              received: 1_234_567,
              total: 1_234_567,
              speed: 0,
              error: '',
              version: '1.0',
              minimumOs: '',
              releasedAt: '2026-10-20T12:00:00Z',
              versionCount: 1,
              size: 1_234_567,
              createdAt: '2026-10-25T10:00:00Z',
              canManage: true,
              icon: '',
            } satisfies LibraryItem,
          ],
          total: 1,
          next: false,
          previous: false,
        },
      })
      return
    }
    if (request.method() === 'POST' && path.startsWith('/api/library/unbind/')) {
      const id = path.split('/').at(-1) ?? ''
      await route.fulfill({
        json: {
          id,
          appId: '1001',
          name: 'Example App',
          bundle: 'com.example.app',
          developer: 'Example Developer',
          developerUrl: 'https://apps.apple.com/developer/id123456',
          description: {},
          source: 'appstore',
          sourceStore: '',
          version: '1.0',
          minimumOs: '16.0',
          platforms: ['iOS', 'iPadOS'],
          releasedAt: '2026-10-20T12:00:00Z',
          size: 1_234_567,
          createdAt: '2026-10-25T10:00:00Z',
          canManage: true,
          versions: [],
          codeSign: {
            status: 'apple_app_store',
            integrity: 'valid',
            signature: 'ok',
            signer: 'Apple iPhone OS Application Signing',
            issuer: 'Apple iPhone Certification Authority',
            teamId: 'TEAM123456',
            identifier: 'com.example.app',
            hasCodeResources: true,
            hasProvisioningProfile: false,
            profileType: '',
            profileDeviceCount: 0,
            profileExpiresAt: '',
            profileExpired: false,
            certExpiresAt: '',
            certExpired: false,
            hasPreEncryptHashes: true,
          },
          fairPlay: {
            encrypted: true,
            sinf: 'absent',
            recipe: 'ready',
            canUnbind: false,
            canBindCurrentAccount: true,
            canBindAnyAccount: true,
            metadata: 'catalog',
            privacy: 'clean',
            accountHint: '',
            portableManifest: 'valid',
            portableRecipeCount: 1,
            portableVerify: 'verified',
            manifestSinfPaths: [],
            manifestReplicationCount: 0,
          },
          sinfs: [],
        } satisfies PackageDetails,
      })
      return
    }
    if (path.startsWith('/api/library/details/')) {
      const id = path.split('/').at(-1) ?? ''
      await route.fulfill({
        json: {
          id,
          appId: '1001',
          name: 'Example App',
          bundle: 'com.example.app',
          developer: 'Example Developer',
          developerUrl: 'https://apps.apple.com/developer/id123456',
          description: {},
          source: 'appstore',
          sourceStore: '',
          version: '1.0',
          minimumOs: '16.0',
          platforms: ['iOS', 'iPadOS'],
          releasedAt: '2026-10-20T12:00:00Z',
          size: 1_234_567,
          createdAt: '2026-10-25T10:00:00Z',
          canManage: true,
          versions: [],
          codeSign: {
            status: 'apple_app_store',
            integrity: 'valid',
            signature: 'ok',
            signer: 'Apple iPhone OS Application Signing',
            issuer: 'Apple iPhone Certification Authority',
            teamId: 'TEAM123456',
            identifier: 'com.example.app',
            hasCodeResources: true,
            hasProvisioningProfile: false,
            profileType: '',
            profileDeviceCount: 0,
            profileExpiresAt: '',
            profileExpired: false,
            certExpiresAt: '',
            certExpired: false,
            hasPreEncryptHashes: true,
          },
          fairPlay: {
            encrypted: true,
            sinf: 'bound',
            recipe: 'absent',
            canUnbind: false,
            canBindCurrentAccount: false,
            canBindAnyAccount: false,
            metadata: 'catalog',
            privacy: 'sinf_traces',
            accountHint: 'fixture@example.test; 0x12345678',
            portableManifest: 'absent',
            portableRecipeCount: 0,
            portableVerify: '',
            manifestSinfPaths: ['Payload/Example.app/SC_Info/Example.sinf'],
            manifestReplicationCount: 2,
          },
          sinfs: [
            {
              path: 'Payload/Example.app/SC_Info/Example.sinf',
              size: 1_032,
              format: 'game',
              scheme: 'itun',
              userHex: '12345678',
              keyId: 5,
              ivivHex: '00112233445566778899aabbccddeeff',
              name: 'fixture@example.test',
              righ: [
                { tag: 'veID', valueHex: '0x00001000', valueDec: 4_096, known: true },
                { tag: 'tran', valueHex: '0xe0000000', valueDec: 3_758_096_384, known: true },
              ],
              privSize: 440,
              privSha256: '0123456789abcdef',
              signSize: 128,
              signZero: false,
              signSha256: 'fedcba9876543210',
              synthetic: false,
              itemMatch: true,
              vendorMatch: true,
              keyMatched: false,
              privVerified: null,
              machoVerify: '',
              userCurrent: false,
              userInKeyring: false,
              userLabel: '',
            },
          ],
        } satisfies PackageDetails,
      })
      return
    }
    if (path === '/api/hostings' && request.method() === 'GET') {
      await route.fulfill({
        json: {
          items: activeHosting
            ? [{ ...activeHosting, name: 'Test app', owner: '', createdAt: '2026-11-09T12:00:00Z' }]
            : [],
          total: activeHosting ? 1 : 0,
          next: false,
          previous: false,
        },
      })
      return
    }
    if (path === '/api/hostings/stop') {
      activeHosting = null
      await route.fulfill({ status: 204 })
      return
    }
    if (/^\/api\/hostings\/test-hosting\/progress\/[a-z0-9]{7}$/.test(path)) {
      await route.fulfill(
        activeHosting
          ? {
              json: {
                stage: 'waiting',
                percent: 0,
                skipped: 0,
                autoStopped: false,
              } satisfies InstallationProgress,
            }
          : { status: 404, json: { code: 'not_found' } },
      )
      return
    }
    if (path === '/api/hostings/test-hosting' && request.method() === 'GET') {
      await route.fulfill(
        activeHosting
          ? {
              json: {
                targetDsid: '',
                targetAccount: '',
                autoStop: true,
                ...activeHosting,
              },
            }
          : { status: 404, json: { code: 'not_found' } },
      )
      return
    }
    if (path === '/api/hostings/test-hosting' && request.method() === 'PUT') {
      if (!activeHosting) {
        await route.fulfill({ status: 404, json: { code: 'not_found' } })
        return
      }
      const patch = request.postDataJSON() as { autoStop: boolean }
      activeHosting = { ...activeHosting, autoStop: patch.autoStop }
      await route.fulfill({
        json: {
          targetDsid: '',
          targetAccount: '',
          autoStop: true,
          ...activeHosting,
        },
      })
      return
    }
    if (path === '/api/hostings/preflight' && request.method() === 'POST') {
      await route.fulfill({
        json: {
          items: [
            {
              id: '01900000-0000-7000-8000-000000000001',
              name: 'Example App',
              icon: '',
              canManage: true,
              fairPlay: 'open',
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
            },
          ],
          keys: drmKeys,
          currentAccountUserHex: drmKeys[0]?.userHex ?? '12345678',
        } satisfies HostingPreflight,
      })
      return
    }
    if (path === '/api/hostings') {
      const body = request.postDataJSON() as {
        targetDsid?: string
        autoStop?: boolean | null
        replaceId?: string
      }
      const key = body?.targetDsid ? drmKeys.find((k) => k.dsid === body.targetDsid) : undefined
      activeHosting = {
        id: 'test-hosting',
        url: 'itms-services://localhost/?action=download-manifest&url=https%3A%2F%2F192.168.50.10%3A8443%2Fmanifests%2Ftest.plist',
        qrUrl:
          'itms-services://?action=download-manifest&url=https%3A%2F%2F192.168.50.10%3A8443%2Fmanifests%2Ftest.plist',
        count: 1,
        icon: '',
        targetDsid: body?.targetDsid ?? '',
        targetAccount: key ? `${key.label}; 0x${key.userHex}` : '',
        autoStop: body?.autoStop ?? activeHosting?.autoStop ?? true,
      }
      await route.fulfill({ status: 201, json: activeHosting })
      return
    }
    if (path === '/api/catalog/selection' || path === '/api/library/selection') {
      const input: Selection = request.postDataJSON()
      const library = path === '/api/library/selection'
      let ids = library ? ['01900000-0000-7000-8000-000000000001'] : apps.map((app) => app.id)
      if (input.ids?.length) ids = ids.filter((id) => input.ids.includes(id))
      await route.fulfill({
        json: library
          ? ({
              ids,
              readyIds: ids,
              manageIds: ids,
              retryIds: [],
              multiVersionIds: [],
            } satisfies LibrarySelectionResult)
          : { ids },
      })
      return
    }
    if (path === '/api/library/versions' && request.method() === 'POST') {
      const input: { ids: string[] } = request.postDataJSON()
      await route.fulfill({
        json: {
          groups: input.ids.map((id) => ({
            id,
            name: 'Example App',
            icon: '',
            versions: [
              {
                id,
                version: '1.0',
                minimumOs: '16.0',
                releasedAt: '2026-10-20T12:00:00Z',
                size: 1_234_567,
                createdAt: '2026-10-25T10:00:00Z',
                canManage: true,
              },
            ],
          })),
        },
      })
      return
    }
    if (path === '/api/catalog/refresh') {
      await route.fulfill({ status: 202 })
      return
    }
    if (path === '/api/store/stores') {
      await route.fulfill({
        json: {
          stores: [
            {
              id: 'hyperion-cs/appleseum-store',
              name: 'Appleseum Store',
              description: '',
              homepage: '',
              releaseId: 'r1',
              syncedAt: '2026-10-25T10:00:00Z',
              draft: false,
              syncing: false,
              error: '',
              appCount: 0,
            },
          ],
          defStore: 'hyperion-cs/appleseum-store',
        },
      })
      return
    }
    if (path === '/api/store/catalog') {
      await route.fulfill({
        json: {
          items: [],
          total: 0,
          next: false,
          previous: false,
          facets: {
            countries: [],
            countryCounts: {},
            hasNoCountry: false,
            categories: [],
            tags: [],
          },
        },
      })
      return
    }
    if (path === '/api/store/selection') {
      await route.fulfill({ json: { ids: [] } })
      return
    }
    await route.fulfill({ status: 204 })
  })
  return {
    setSignedInAt: (value: string) => (signedInAt = value),

    setState: ({ mode, auth, catalog, ...rest }: StateOverrides) => {
      Object.assign(overrides, rest)
      overrides.mode = { ...overrides.mode, ...mode }
      overrides.auth = { ...overrides.auth, ...auth }
      overrides.catalog = { ...overrides.catalog, ...catalog }
    },

    setHosting: (value: typeof activeHosting) => {
      activeHosting = value
    },
  }
}

export async function chooseOption(page: Page, label: string, value: string) {
  await page.getByRole('button', { name: label, exact: true }).click()
  const dialog = page.getByRole('dialog', { name: label, exact: true })
  if (await dialog.getByRole('combobox').count()) {
    await dialog.getByRole('combobox').fill(value)
    await dialog.getByRole('option').click()
  } else await dialog.getByRole('option').filter({ hasText: value }).click()
  await expect(dialog).toHaveCount(0)
  await page.waitForFunction(() => !history.state?.modal)
}

export async function publicPreview(page: Page) {
  const preview = test.info().project.use.baseURL!
  await page.route('https://appleseum.test/**', async (route) => {
    const url = new URL(route.request().url())
    const response = await route.fetch({ url: new URL(url.pathname + url.search, preview).href })
    // The preview serves extensionless route pages untyped; WebKit downloads a fulfilled untyped page.
    const page = route.request().resourceType() === 'document'
    await route.fulfill({ response, ...(page && { contentType: 'text/html' }) })
  })
  await page.addInitScript(() => localStorage.setItem('appleseum.sessionKey', 'a'.repeat(43)))
}
