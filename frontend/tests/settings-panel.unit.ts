import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createDemo } from '../src/api/demo.ts'
import type {
  DeviceExport,
  DeviceImportResult,
  DeviceList,
  DeviceSummary,
} from '../src/api/types.ts'
import { deviceOptions } from '../src/views/deviceOptions.ts'

test('device options keep custom saved locale and timeZone values selectable', () => {
  const options = deviceOptions({ locale: 'xx-CUSTOM', timeZone: 'Custom/Zone' })
  assert.ok(options.locale.some((item) => item.value === 'xx-CUSTOM'))
  assert.ok(options.timeZone.some((item) => item.value === 'Custom/Zone'))
  const defaults = deviceOptions()
  assert.ok(defaults.locale.some((item) => item.value === 'en-US'))
  assert.ok(defaults.timeZone.some((item) => item.value === 'UTC'))
})

test('device manager enforces current-device delete guard and portable round-trip', async () => {
  let nowMs = Date.UTC(2_026, 11, 18, 12, 0, 0)
  const { request } = createDemo(() => {
    nowMs += 1_000
    return nowMs
  })

  const initial: DeviceList = await request('/admin/devices').json()
  assert.equal(initial.items.length, 1)
  const current = initial.items[0]!
  assert.equal(current.current, true)

  const refuseCurrent = request('/admin/devices/delete', 'POST', { ids: [current.id] })
  assert.equal(refuseCurrent.status, 409)
  assert.deepEqual(await refuseCurrent.json(), { code: 'device_in_use' })

  const second: DeviceSummary = await request('/admin/devices', 'POST').json()
  assert.equal(second.current, false)

  const badImport = request('/admin/devices/import', 'POST', { data: 'not-valid' })
  assert.equal(badImport.status, 400)
  assert.deepEqual(await badImport.json(), { code: 'invalid_device_data' })

  const exported: DeviceExport = await request('/admin/devices/export', 'POST', {
    ids: [current.id, second.id],
  }).json()
  assert.equal(exported.count, 2)
  assert.equal(exported.token, '')

  await request('/admin/devices/' + second.id + '/activate', 'POST')
  assert.equal(request('/admin/devices/delete', 'POST', { ids: [current.id] }).status, 204)

  const reimported: DeviceImportResult = await request('/admin/devices/import', 'POST', {
    data: exported.json,
  }).json()
  assert.equal(reimported.items.length, 2)

  const after: DeviceList = await request('/admin/devices').json()
  assert.equal(after.items.length, 2)
  assert.equal(after.items.filter((item) => item.current).length, 1)
  assert.equal(after.items.find((item) => item.id === second.id)?.current, true)

  // Missing device ID returns 404 not_found on export and delete.
  const missingExport = request('/admin/devices/export', 'POST', {
    ids: ['00000000-0000-4000-8000-999999999999'],
  })
  assert.equal(missingExport.status, 404)
  assert.deepEqual(await missingExport.json(), { code: 'not_found' })
  const missingDelete = request('/admin/devices/delete', 'POST', {
    ids: ['00000000-0000-4000-8000-999999999999'],
  })
  assert.equal(missingDelete.status, 404)
  assert.deepEqual(await missingDelete.json(), { code: 'not_found' })

  // Importing over the active device ends the active Apple account session.
  const activeExport: DeviceExport = await request('/admin/devices/export', 'POST', {
    ids: [second.id],
  }).json()
  const activeReimport = request('/admin/devices/import', 'POST', { data: activeExport.token })
  assert.equal(activeReimport.status, 200)
  assert.equal((await request('/state').json()).account, null)
})
