import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createMultiTap } from '../src/composables/useMultiTap.ts'

test('createMultiTap triggers on 3 rapid taps and resets after pauses or manual reset', () => {
  let time = 1_000
  let triggers = 0
  const { tap, reset } = createMultiTap(
    3,
    2_000,
    () => {
      triggers++
    },
    () => time,
  )

  for (let i = 0; i < 2; i++) {
    time += 200
    tap()
  }
  assert.equal(triggers, 0)

  time += 2_001
  tap()
  assert.equal(triggers, 0)

  time += 200
  tap()
  assert.equal(triggers, 0)

  time += 200
  tap()
  assert.equal(triggers, 1)

  // Subsequent trigger requires a fresh sequence of 3 taps.
  for (let i = 0; i < 2; i++) {
    time += 100
    tap()
  }
  assert.equal(triggers, 1)

  reset()
  time += 100
  tap()
  assert.equal(triggers, 1)

  for (let i = 0; i < 2; i++) {
    time += 100
    tap()
  }
  assert.equal(triggers, 2)
})
