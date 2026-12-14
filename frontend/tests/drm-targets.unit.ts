import assert from 'node:assert/strict'
import { test } from 'node:test'
import type {
  Account,
  DrmKeySummary,
  HostingPreflight,
  HostingPreflightItem,
} from '../src/api/types.ts'
import {
  buildHostingTargets,
  defaultHostingTargetValue,
  formatSinfTargetLabel,
  otherAccountOption,
  hostingTargetSelectOptions,
} from '../src/composables/useDrmTargets.ts'

function makeItem(overrides: Partial<HostingPreflightItem> = {}): HostingPreflightItem {
  return {
    id: '01900000-0000-7000-8000-000000000001',
    name: 'Example App',
    icon: '',
    canManage: true,
    fairPlay: 'bound',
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
    ...overrides,
  }
}

function makeKey(overrides: Partial<DrmKeySummary> = {}): DrmKeySummary {
  return {
    dsid: '12345',
    label: 'user@example.test',
    userHex: '12345678',
    keyIds: [5],
    source: 'auto',
    current: true,
    updatedAt: '2026-10-25T10:00:00Z',
    ...overrides,
  }
}

const sampleAccount: Account = {
  email: 'signedin@example.test',
  name: 'Signed In',
  id: '12345',
  country: 'RU',
  storefront: '143469',
  signedInAt: '',
}

test('formatSinfTargetLabel extracts concise name without duplicating userHex', () => {
  assert.equal(
    formatSinfTargetLabel('first@example.test; First Name; 0x12345678', '12345678'),
    'first@example.test (0x12345678)',
  )
  assert.equal(
    formatSinfTargetLabel('user@example.test; 0xAABBCCDD', 'aabbccdd'),
    'user@example.test (0xaabbccdd)',
  )
  assert.equal(formatSinfTargetLabel('0x12345678', '12345678'), '0x12345678')
  assert.equal(formatSinfTargetLabel('', 'AABBCCDD'), '0xaabbccdd')
})

test('buildHostingTargets includes current keyless account without duplicating matching sinf', () => {
  const preflight: HostingPreflight = {
    items: [
      makeItem({
        fairPlay: 'bound',
        sinfUserHex: '12345678',
        accountHint: 'signedin@example.test; 0x12345678',
      }),
    ],
    keys: [],
    currentAccountUserHex: '12345678',
  }

  const candidates = buildHostingTargets(preflight, sampleAccount)
  assert.equal(candidates.length, 1)
  assert.deepEqual(candidates[0], {
    value: 'current:12345678',
    label: 'signedin@example.test (0x12345678)',
    detail: 'Current account; no DRM key',
    userHex: '12345678',
    dsid: '',
    hint: 'signedin@example.test; 0x12345678',
  })
  assert.equal(defaultHostingTargetValue(candidates, preflight.keys), 'current:12345678')
})

test('buildHostingTargets proposes unique sinf accounts when signed out with no keys', () => {
  const preflight: HostingPreflight = {
    items: [
      makeItem({
        id: 'app-1',
        fairPlay: 'bound',
        sinfUserHex: 'aaaaaaaa',
        accountHint: 'alpha@example.test; 0xaaaaaaaa',
      }),
      makeItem({
        id: 'app-2',
        fairPlay: 'bound',
        sinfUserHex: 'aaaaaaaa',
        accountHint: 'alpha@example.test; 0xaaaaaaaa',
      }),
      makeItem({
        id: 'app-3',
        fairPlay: 'bound',
        sinfUserHex: 'bbbbbbbb',
        accountHint: 'beta@example.test; 0xbbbbbbbb',
      }),
    ],
    keys: [],
    currentAccountUserHex: '',
  }

  const candidates = buildHostingTargets(preflight, null)
  assert.equal(candidates.length, 2)
  assert.equal(candidates[0]?.value, 'sinf:aaaaaaaa')
  assert.equal(candidates[0]?.label, 'alpha@example.test (0xaaaaaaaa)')
  assert.equal(candidates[0]?.detail, 'From file; no DRM key')
  assert.equal(candidates[0]?.dsid, '')
  assert.equal(candidates[1]?.value, 'sinf:bbbbbbbb')
  assert.equal(candidates[1]?.label, 'beta@example.test (0xbbbbbbbb)')
  assert.equal(defaultHostingTargetValue(candidates, preflight.keys), 'sinf:aaaaaaaa')
})

test('buildHostingTargets returns empty candidates and other-account option for keyless portable only', () => {
  const preflight: HostingPreflight = {
    items: [makeItem({ fairPlay: 'portable' })],
    keys: [],
    currentAccountUserHex: '',
  }

  const candidates = buildHostingTargets(preflight, null)
  assert.equal(candidates.length, 0)
  assert.equal(defaultHostingTargetValue(candidates, preflight.keys), '')
  assert.deepEqual(hostingTargetSelectOptions(candidates), [
    { value: otherAccountOption, label: 'Another account' },
  ])
})

test('buildHostingTargets prefers keyring entry and appends foreign sinf without duplicates', () => {
  const keys = [makeKey({ dsid: '12345', userHex: '12345678', current: true })]
  const preflight: HostingPreflight = {
    items: [
      makeItem({
        id: 'app-1',
        fairPlay: 'bound',
        sinfUserHex: '12345678',
        accountHint: 'user@example.test; 0x12345678',
      }),
      makeItem({
        id: 'app-2',
        fairPlay: 'bound',
        sinfUserHex: 'deadbeef',
        accountHint: 'foreign@example.test; 0xdeadbeef',
      }),
    ],
    keys,
    currentAccountUserHex: '12345678',
  }

  const candidates = buildHostingTargets(preflight, sampleAccount)
  assert.equal(candidates.length, 2)
  assert.equal(candidates[0]?.value, 'key:12345')
  assert.equal(candidates[0]?.dsid, '12345')
  assert.equal(candidates[1]?.value, 'sinf:deadbeef')
  assert.equal(candidates[1]?.detail, 'From file; no DRM key')
  assert.equal(defaultHostingTargetValue(candidates, keys), 'key:12345')
})
