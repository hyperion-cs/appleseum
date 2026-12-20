import assert from 'node:assert/strict'
import { afterEach, beforeEach, test } from 'node:test'
import { notifications, type NotificationAction } from '../src/composables/notifications.ts'

beforeEach(() => notifications.clearAll())
afterEach(() => notifications.clearAll())

test('persistent notification preserves null duration, action, and dismiss callback', () => {
  let clicked = 0
  let dismissed = 0
  const action: NotificationAction = { label: 'Retry', onClick: () => clicked++ }
  notifications.push({
    text: 'No connection',
    kind: 'error',
    durationMs: null,
    slot: 'conn',
    action,
    onDismiss: () => dismissed++,
  })

  assert.equal(notifications.items.length, 1)
  const entry = notifications.items[0]!
  assert.equal(entry.durationMs, null)
  assert.equal(entry.kind, 'error')
  assert.equal(entry.action, action)
  entry.action!.onClick()
  entry.onDismiss!()
  assert.equal(clicked, 1)
  assert.equal(dismissed, 1)
})

test('stack overflow evicts oldest timed notice before evicting a persistent one', () => {
  notifications.push({ text: 'persistent', durationMs: null, slot: 'p' })
  notifications.push({ text: 't1' })
  notifications.push({ text: 't2' })
  notifications.push({ text: 't3' })
  notifications.push({ text: 't4' })

  assert.equal(notifications.items.length, 4)
  assert.deepEqual(
    notifications.items.map((item) => item.text),
    ['persistent', 't2', 't3', 't4'],
  )
})

test('pushing with a slot replaces prior notice in that slot and clear removes only it', () => {
  notifications.push({ text: 'first', durationMs: null, slot: 'a' })
  notifications.push({ text: 'other', durationMs: null, slot: 'b' })
  notifications.push({ text: 'second', durationMs: null, slot: 'a' })

  assert.deepEqual(
    notifications.items.map((item) => item.text),
    ['other', 'second'],
  )

  notifications.clear('a')
  assert.deepEqual(
    notifications.items.map((item) => item.text),
    ['other'],
  )
})
