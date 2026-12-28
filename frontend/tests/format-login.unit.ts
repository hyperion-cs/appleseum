import assert from 'node:assert/strict'
import { test } from 'node:test'
import { formatLogin } from '../src/i18n/format.ts'

test('formatLogin formats phone handles and preserves emails', () => {
  assert.equal(formatLogin('user@example.test'), 'user@example.test')
  assert.equal(formatLogin('79017543267'), '+7 (901) 754-32-67')
  assert.equal(formatLogin('15551234567'), '+1 (555) 123-4567')
  assert.equal(formatLogin('442079460958'), '+442079460958')
  assert.equal(formatLogin('12345'), '12345')
  assert.equal(formatLogin('not-a-phone'), 'not-a-phone')
})
