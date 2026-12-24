import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createRowActivator, doubleTapMs } from '../src/components/rowActivation.ts'

test('touch and pen double-taps activate once and deduplicate trailing dblclick', () => {
  for (const type of ['touch', 'pen']) {
    const a = createRowActivator()
    const row = {}
    a.pointer(type)
    assert.equal(a.click(row, 1_000), false)
    a.pointer(type)
    assert.equal(a.click(row, 1_000 + doubleTapMs), true)
    assert.equal(a.dblclick(1_000 + doubleTapMs + 10), false)
    assert.equal(a.dblclick(1_000 + doubleTapMs * 2 + 1), true)
  }
})

test('double-tap ignores slow taps, alternating rows, and canceled pending taps', () => {
  const a = createRowActivator()
  const rowA = {}
  const rowB = {}

  a.pointer('touch')
  assert.equal(a.click(rowA, 1_000), false)
  assert.equal(a.click(rowA, 1_000 + doubleTapMs + 1), false)

  assert.equal(a.click(rowB, 1_500), false)
  assert.equal(a.click(rowA, 1_600), false)

  a.cancel()
  assert.equal(a.click(rowA, 1_700), false)

  a.cancel(rowB)
  assert.equal(a.click(rowA, 1_800), true)

  assert.equal(a.click(rowA, 2_300), false)
  a.cancel(rowA)
  assert.equal(a.click(rowA, 2_400), false)
})

test('mouse clicks rely on native dblclick regardless of spacing or prior pointerdown', () => {
  const a = createRowActivator()
  const row = {}
  assert.equal(a.dblclick(1_000), true)
  a.pointer('mouse')
  assert.equal(a.click(row, 2_000), false)
  assert.equal(a.click(row, 2_100), false)
  assert.equal(a.dblclick(2_550), true)
})
