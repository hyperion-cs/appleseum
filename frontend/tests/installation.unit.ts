import './httpEnvironment.ts'
import assert from 'node:assert/strict'
import { test, type TestContext } from 'node:test'
import { setImmediate } from 'node:timers/promises'
import { useInstallation } from '../src/composables/useInstallation.ts'
import { installationLink } from '../src/platform/installation.ts'
import type { InstallationProgress } from '../src/api/types.ts'
import { createTestRenderer } from './sfc.ts'

const source =
  'itms-services://?action=download-manifest&url=' +
  encodeURIComponent('https://host.test/manifests/hosting.plist')
const at = (
  stage: InstallationProgress['stage'],
  percent = 0,
  autoStopped = false,
): InstallationProgress => ({
  stage,
  percent,
  skipped: 0,
  autoStopped,
})

function mount(t: TestContext) {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let installation!: ReturnType<typeof useInstallation>
  const app = createTestRenderer().createApp({
    setup() {
      installation = useInstallation(() => 'hosting')
      return () => null
    },
  })
  app.mount({})
  let mounted = true
  const unmount = () => {
    if (mounted) app.unmount()
    mounted = false
  }
  t.after(unmount)
  return { installation, unmount }
}

function trace(link: string) {
  return new URL(new URL(link).searchParams.get('url')!).searchParams.get('trace_id')!
}

test('install links put the trace inside the encoded manifest URL', () => {
  const link = new URL(installationLink(source, 'abc1234'))
  assert.equal(link.searchParams.get('action'), 'download-manifest')
  assert.equal(link.searchParams.has('trace_id'), false)
  const manifest = new URL(link.searchParams.get('url')!)
  assert.equal(manifest.pathname, '/manifests/hosting.plist')
  assert.equal(manifest.searchParams.get('trace_id'), 'abc1234')
  assert.equal(manifest.searchParams.has('lang'), false)
  assert.equal(new URL(source).searchParams.get('url'), 'https://host.test/manifests/hosting.plist')

  const localized = new URL(installationLink(source, 'abc1234', 'ru'))
  assert.equal(localized.searchParams.has('lang'), false)
  const localizedManifest = new URL(localized.searchParams.get('url')!)
  assert.equal(localizedManifest.searchParams.get('trace_id'), 'abc1234')
  assert.equal(localizedManifest.searchParams.get('lang'), 'ru')
})

test('only explicit installation starts polling; delays and interruptions warn without ending it', async (t) => {
  let status = at('waiting')
  let reads = 0
  t.mock.method(globalThis, 'fetch', async () => {
    reads++
    return Response.json(status)
  })
  const { installation } = mount(t)
  t.mock.timers.tick(20_000)
  await setImmediate()
  assert.equal(reads, 0)
  assert.equal(installation.requested.value, false)
  const link = installation.start(source)
  assert.match(trace(link), /^[a-z0-9]{7}$/)
  await setImmediate()
  t.mock.timers.tick(9_999)
  await setImmediate()
  assert.equal(installation.warning.value, '')
  t.mock.timers.tick(1)
  assert.equal(installation.warning.value, 'installation_no_manifest')
  status = at('manifest')
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.stage.value, 'manifest')
  assert.equal(installation.warning.value, 'installation_no_ipa')
  status = at('waitingIpa')
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.stage.value, 'waitingIpa')
  status = at('transferring', 43)
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.stage.value, 'transferring')
  assert.equal(installation.progress.value?.percent, 43)
  assert.equal(installation.warning.value, '')
  status = at('interrupted', 43)
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.warning.value, 'installation_interrupted')
  assert.equal(installation.error.value, '')
  // The device reconnects: observation never stopped, so the transfer is seen again.
  status = at('transferring', 60)
  const before = reads
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(reads, before + 1)
  assert.equal(installation.warning.value, '')
  assert.equal(installation.progress.value?.percent, 60)
})

test('late responses from an earlier attempt or a closed dialog cannot update or restart observation', async (t) => {
  const responses: Array<(value: Response) => void> = []
  t.mock.method(
    globalThis,
    'fetch',
    () => new Promise<Response>((resolve) => responses.push(resolve)),
  )
  const { installation, unmount } = mount(t)
  const first = trace(installation.start(source))
  const second = trace(installation.start(source))
  assert.notEqual(first, second)
  assert.equal(responses.length, 2)
  responses[0]!(Response.json(at('waitingIpa')))
  await setImmediate()
  assert.equal(installation.progress.value, null)
  unmount()
  responses[1]!(Response.json(at('waitingIpa')))
  await setImmediate()
  t.mock.timers.tick(20_000)
  await setImmediate()
  assert.equal(responses.length, 2)
  assert.equal(installation.progress.value, null)
})

test('completion ends polling, and a new attempt resets the ten-second warning', async (t) => {
  let status = at('complete', 100)
  let reads = 0
  t.mock.method(globalThis, 'fetch', async () => {
    reads++
    return Response.json(status)
  })
  const { installation } = mount(t)
  installation.start(source)
  await setImmediate()
  assert.equal(installation.stage.value, 'complete')
  status = at('waiting')
  t.mock.timers.tick(70_000)
  await setImmediate()
  assert.equal(reads, 1)
  assert.equal(installation.stage.value, 'complete')
  installation.start(source)
  await setImmediate()
  assert.equal(installation.stage.value, 'waiting')
  assert.equal(installation.warning.value, '')
  t.mock.timers.tick(10_000)
  await setImmediate()
  assert.equal(installation.warning.value, 'installation_no_manifest')
})

for (const outcome of ['failed', 'expired', 'unavailable'] as const) {
  test(`${outcome}: a terminal outcome ends observation`, async (t) => {
    let status = at('waitingIpa')
    let broken = false
    let reads = 0
    t.mock.method(globalThis, 'fetch', async () => {
      reads++
      return broken
        ? Response.json({ code: 'server_unavailable' }, { status: 503 })
        : Response.json(status)
    })
    const { installation } = mount(t)
    installation.start(source)
    await setImmediate()
    if (outcome === 'failed') status = at('failed')
    if (outcome === 'expired') status = at('waiting')
    if (outcome === 'unavailable') broken = true
    t.mock.timers.tick(1_000)
    await setImmediate()
    if (outcome === 'unavailable') {
      // One or two failed reads are a blip; the third in a row is not.
      assert.equal(installation.error.value, '')
      t.mock.timers.tick(1_000)
      await setImmediate()
      assert.equal(installation.error.value, '')
      t.mock.timers.tick(1_000)
      await setImmediate()
    }
    const expected = {
      failed: 'installation_manifest_failed',
      expired: 'installation_status_expired',
      unavailable: 'installation_status_unavailable',
    }[outcome]
    assert.equal(installation.error.value, expected)
    assert.equal(installation.warning.value, '')
    const before = reads
    t.mock.timers.tick(20_000)
    await setImmediate()
    assert.equal(reads, before)
  })
}

test('a read failure followed by success keeps observing without an error', async (t) => {
  let broken = true
  t.mock.method(globalThis, 'fetch', async () =>
    broken
      ? Response.json({ code: 'server_unavailable' }, { status: 503 })
      : Response.json(at('transferring', 10)),
  )
  const { installation } = mount(t)
  installation.start(source)
  await setImmediate()
  t.mock.timers.tick(1_000)
  await setImmediate()
  broken = false
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.error.value, '')
  assert.equal(installation.progress.value?.percent, 10)
  broken = true
  for (let i = 0; i < 2; i++) {
    t.mock.timers.tick(1_000)
    await setImmediate()
  }
  assert.equal(installation.error.value, '')
})

test('stopping observation discards pending replies and cancels both timers without closing its scope', async (t) => {
  let finish!: (value: Response) => void
  let reads = 0
  t.mock.method(globalThis, 'fetch', () => {
    reads++
    return new Promise<Response>((resolve) => {
      finish = resolve
    })
  })
  const { installation } = mount(t)
  installation.start(source)
  installation.stop()
  finish(Response.json(at('waitingIpa')))
  await setImmediate()
  t.mock.timers.tick(20_000)
  await setImmediate()
  assert.equal(reads, 1)
  assert.equal(installation.progress.value, null)
  assert.equal(installation.warning.value, '')
  assert.equal(installation.error.value, '')
})

test('passive observation stays hidden while waiting, tolerates pre-scan errors, and activates on manifest', async (t) => {
  let status = at('waiting')
  let broken = false
  let reads = 0
  t.mock.method(globalThis, 'fetch', async () => {
    reads++
    return broken
      ? Response.json({ code: 'server_unavailable' }, { status: 503 })
      : Response.json(status)
  })
  const { installation } = mount(t)
  const observed = installation.observe(source, 'qr12345')
  assert.equal(trace(observed), 'qr12345')
  await setImmediate()
  assert.equal(installation.visible.value, false)
  assert.equal(installation.requested.value, false)
  t.mock.timers.tick(20_000)
  await setImmediate()
  assert.equal(installation.visible.value, false)
  assert.equal(installation.warning.value, '')
  assert.equal(installation.error.value, '')

  broken = true
  for (let i = 0; i < 3; i++) {
    t.mock.timers.tick(1_000)
    await setImmediate()
  }
  const stoppedAt = reads
  assert.equal(installation.visible.value, false)
  assert.equal(installation.error.value, '')
  t.mock.timers.tick(10_000)
  await setImmediate()
  assert.equal(reads, stoppedAt)

  broken = false
  status = at('manifest')
  installation.observe(source, 'qr12345')
  await setImmediate()
  assert.equal(installation.visible.value, true)
  assert.equal(installation.stage.value, 'manifest')
  assert.equal(installation.warning.value, '')
  t.mock.timers.tick(10_000)
  await setImmediate()
  assert.equal(installation.warning.value, 'installation_no_ipa')

  status = at('transferring', 55)
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.progress.value?.percent, 55)
  assert.equal(installation.warning.value, '')

  status = at('complete', 100)
  t.mock.timers.tick(1_000)
  await setImmediate()
  const finishedAt = reads
  assert.equal(installation.stage.value, 'complete')
  assert.equal(installation.visible.value, true)
  t.mock.timers.tick(5_000)
  await setImmediate()
  assert.equal(reads, finishedAt)
})

test('explicit start replaces passive observation and non-manifest links never poll', async (t) => {
  let reads = 0
  t.mock.method(globalThis, 'fetch', async () => {
    reads++
    return Response.json(at('waiting'))
  })
  const { installation } = mount(t)
  assert.equal(installation.observe('about:blank#demo', 'abc1234'), 'about:blank#demo')
  t.mock.timers.tick(5_000)
  await setImmediate()
  assert.equal(reads, 0)

  const passive = installation.observe(source, 'abc1234')
  assert.equal(trace(passive), 'abc1234')
  await setImmediate()
  const explicit = installation.start(source, 'en')
  assert.notEqual(trace(explicit), 'abc1234')
  assert.equal(new URL(new URL(explicit).searchParams.get('url')!).searchParams.get('lang'), 'en')
  assert.equal(installation.requested.value, true)
  assert.equal(installation.visible.value, true)
})

test('not_found during progress polling stops silently and notifies caller', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  for (const mode of ['observe', 'start'] as const) {
    let ended = 0
    let reads = 0
    let installation!: ReturnType<typeof useInstallation>
    const app = createTestRenderer().createApp({
      setup() {
        installation = useInstallation(
          () => 'hosting',
          () => {
            ended++
          },
        )
        return () => null
      },
    })
    app.mount({})
    t.after(() => app.unmount())
    t.mock.method(globalThis, 'fetch', async () => {
      reads++
      return Response.json({ code: 'not_found' }, { status: 404 })
    })
    if (mode === 'observe') installation.observe(source, 'qr12345')
    else installation.start(source)
    await setImmediate()
    assert.equal(ended, 1)
    assert.equal(installation.error.value, '')
    t.mock.timers.tick(10_000)
    await setImmediate()
    assert.equal(reads, 1)
  }
})

test('autoStopped completion stops polling, preserves progress, and notifies onAutoStopped', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let ended = 0
  let autoStopped = 0
  let reads = 0
  let status = at('waiting')
  let installation!: ReturnType<typeof useInstallation>
  const app = createTestRenderer().createApp({
    setup() {
      installation = useInstallation(
        () => 'hosting',
        () => {
          ended++
        },
        () => {
          autoStopped++
        },
      )
      return () => null
    },
  })
  app.mount({})
  t.after(() => app.unmount())
  t.mock.method(globalThis, 'fetch', async () => {
    reads++
    return Response.json(status)
  })
  installation.observe(source, 'qr12345')
  assert.equal(installation.observing.value, true)
  await setImmediate()
  status = at('complete', 100, true)
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(autoStopped, 1)
  assert.equal(ended, 0)
  assert.equal(installation.observing.value, false)
  assert.equal(installation.progress.value?.autoStopped, true)
  const before = reads
  t.mock.timers.tick(5_000)
  await setImmediate()
  assert.equal(reads, before)
  installation.reset()
  assert.equal(installation.visible.value, false)
  assert.equal(installation.progress.value, null)
})

test('standby observation preserves error or completion until the new trace starts progressing', async (t) => {
  let status = at('waitingIpa')
  let broken = false
  let reads = 0
  t.mock.method(globalThis, 'fetch', async () => {
    reads++
    return broken
      ? Response.json({ code: 'server_unavailable' }, { status: 503 })
      : Response.json(status)
  })
  const { installation } = mount(t)
  installation.start(source)
  await setImmediate()
  status = at('failed')
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.error.value, 'installation_manifest_failed')
  assert.equal(installation.observing.value, false)

  // Standby keeps the terminal error banner visible while the new trace is waiting.
  status = at('waiting')
  installation.observe(source, 'qr22222', true)
  assert.equal(installation.observing.value, true)
  assert.equal(installation.error.value, 'installation_manifest_failed')
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.error.value, 'installation_manifest_failed')
  assert.equal(installation.stage.value, 'failed')

  // Standby failures stop standby polling without clobbering the displayed error.
  broken = true
  for (let i = 0; i < 3; i++) {
    t.mock.timers.tick(1_000)
    await setImmediate()
  }
  const stoppedAt = reads
  assert.equal(installation.observing.value, false)
  assert.equal(installation.error.value, 'installation_manifest_failed')
  t.mock.timers.tick(5_000)
  await setImmediate()
  assert.equal(reads, stoppedAt)

  // A new standby trace promotes cleanly once the device starts downloading.
  broken = false
  status = at('waiting')
  installation.observe(source, 'qr33333', true)
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.error.value, 'installation_manifest_failed')
  status = at('transferring', 40)
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.error.value, '')
  assert.equal(installation.stage.value, 'transferring')
  assert.equal(installation.progress.value?.percent, 40)
  assert.equal(installation.visible.value, true)

  status = at('complete', 100)
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.stage.value, 'complete')

  // Standby after non-auto-stopped completion preserves completion until the next scan starts.
  status = at('waiting')
  installation.observe(source, 'qr44444', true)
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.stage.value, 'complete')
  status = at('manifest')
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.stage.value, 'manifest')
})

test('observe adds ?observe=1 while explicit start never does', async (t) => {
  const urls: string[] = []
  t.mock.method(globalThis, 'fetch', async (input: string | URL | Request) => {
    urls.push(String(input))
    return Response.json(at('waiting'))
  })
  const { installation } = mount(t)
  installation.observe(source, 'qr12345')
  await setImmediate()
  assert.match(urls[0]!, /\/hostings\/hosting\/progress\/qr12345\?observe=1$/)
  installation.start(source)
  await setImmediate()
  assert.match(urls[1]!, /\/hostings\/hosting\/progress\/[a-z0-9]{7}$/)
})

test('passive observe ignores a stale terminal foreign trace on open and activates on a new one', async (t) => {
  let status: InstallationProgress = { ...at('complete', 100), trace: 'old1111' }
  t.mock.method(globalThis, 'fetch', async () => Response.json(status))
  const { installation } = mount(t)
  installation.observe(source, 'qr12345')
  await setImmediate()
  assert.equal(installation.visible.value, false)
  assert.equal(installation.observing.value, true)

  // Polling keeps ignoring the same stale completed foreign trace.
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.visible.value, false)

  // A new foreign attempt activates cleanly.
  status = { ...at('transferring', 25), trace: 'new2222' }
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.visible.value, true)
  assert.equal(installation.stage.value, 'transferring')
  assert.equal(installation.progress.value?.percent, 25)
})

test('passive observe hides the badge silently when ambiguous and resumes when one attempt remains', async (t) => {
  let status: InstallationProgress = { ...at('transferring', 30), trace: 'ph11111' }
  t.mock.method(globalThis, 'fetch', async () => Response.json(status))
  const { installation } = mount(t)
  installation.observe(source, 'qr12345')
  await setImmediate()
  assert.equal(installation.visible.value, true)
  assert.equal(installation.progress.value?.percent, 30)

  status = { ...at('waiting'), ambiguous: true }
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.visible.value, false)
  assert.equal(installation.error.value, '')
  assert.equal(installation.warning.value, '')
  assert.equal(installation.observing.value, true)

  status = { ...at('transferring', 70), trace: 'ph22222' }
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.visible.value, true)
  assert.equal(installation.progress.value?.percent, 70)
  assert.equal(installation.error.value, '')
})

test('standby observe ignores the previously completed foreign trace and promotes on a new one', async (t) => {
  let status: InstallationProgress = { ...at('complete', 100), trace: 'ph11111' }
  t.mock.method(globalThis, 'fetch', async () => Response.json(status))
  const { installation } = mount(t)
  installation.observe(source, 'qr12345')
  await setImmediate()
  assert.equal(installation.visible.value, false)

  // Activate on a real foreign attempt and let it complete.
  status = { ...at('transferring', 50), trace: 'ph11111' }
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.visible.value, true)
  status = { ...at('complete', 100), trace: 'ph11111' }
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.stage.value, 'complete')

  // Standby ignores ph11111 while it stays complete, then promotes on ph22222.
  installation.observe(source, 'qr22222', true)
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.stage.value, 'complete')
  assert.equal(installation.progress.value?.trace, 'ph11111')
  assert.equal(installation.observing.value, true)

  status = { ...at('manifest'), trace: 'ph22222' }
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.stage.value, 'manifest')
  assert.equal(installation.progress.value?.trace, 'ph22222')
})

test('standby after unavailable error during transferring promotes when that same trace completes', async (t) => {
  let status: InstallationProgress = { ...at('transferring', 40), trace: 'ph11111' }
  let broken = false
  t.mock.method(globalThis, 'fetch', async () =>
    broken ? Response.json({ code: 'server_unavailable' }, { status: 503 }) : Response.json(status),
  )
  const { installation } = mount(t)
  installation.observe(source, 'qr12345')
  await setImmediate()
  assert.equal(installation.stage.value, 'transferring')

  broken = true
  for (let i = 0; i < 3; i++) {
    t.mock.timers.tick(1_000)
    await setImmediate()
  }
  assert.equal(installation.error.value, 'installation_status_unavailable')

  broken = false
  status = { ...at('complete', 100), trace: 'ph11111' }
  installation.observe(source, 'qr22222', true)
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.error.value, '')
  assert.equal(installation.stage.value, 'complete')
  assert.equal(installation.progress.value?.trace, 'ph11111')
})

test('switching foreign trace in passive observe resets the 10s delay timer', async (t) => {
  let status: InstallationProgress = { ...at('manifest'), trace: 'ph11111' }
  t.mock.method(globalThis, 'fetch', async () => Response.json(status))
  const { installation } = mount(t)
  installation.observe(source, 'qr12345')
  await setImmediate()
  t.mock.timers.tick(10_000)
  await setImmediate()
  assert.equal(installation.warning.value, 'installation_no_ipa')

  status = { ...at('manifest'), trace: 'ph22222' }
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.warning.value, '')
  t.mock.timers.tick(9_999)
  await setImmediate()
  assert.equal(installation.warning.value, '')
  t.mock.timers.tick(1)
  assert.equal(installation.warning.value, 'installation_no_ipa')
})

test('after ambiguous passive observe, a terminal foreign trace stays hidden until a new active attempt arrives', async (t) => {
  let status: InstallationProgress = { ...at('transferring', 50), trace: 'ph11111' }
  t.mock.method(globalThis, 'fetch', async () => Response.json(status))
  const { installation } = mount(t)
  installation.observe(source, 'qr12345')
  await setImmediate()
  assert.equal(installation.visible.value, true)

  status = { ...at('waiting'), ambiguous: true }
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.visible.value, false)

  // Both devices finished before the next poll: do not pop up one of them out of nowhere.
  status = { ...at('complete', 100), trace: 'ph22222' }
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.visible.value, false)
  assert.equal(installation.observing.value, true)

  // A new active attempt still activates normally.
  status = { ...at('manifest'), trace: 'ph33333' }
  t.mock.timers.tick(1_000)
  await setImmediate()
  assert.equal(installation.visible.value, true)
  assert.equal(installation.stage.value, 'manifest')
  assert.equal(installation.progress.value?.trace, 'ph33333')
})
