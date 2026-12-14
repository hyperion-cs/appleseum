import './httpEnvironment.ts'
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { setImmediate } from 'node:timers/promises'
import { ref } from 'vue'
import { useHostings } from '../src/composables/useHostings.ts'
import type { State } from '../src/api/types.ts'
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
