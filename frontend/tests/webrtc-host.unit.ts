import assert from 'node:assert/strict'
import { test } from 'node:test'
import { resolveWebrtcHosting } from '../src/platform/webrtcHost.ts'

class FakePeerConnection {
  static instances: FakePeerConnection[] = []
  iceGatheringState: RTCIceGatheringState = 'gathering'
  localDescription: RTCSessionDescription | null = null
  closed = false
  onicecandidate: ((event: { candidate: { candidate: string } | null }) => void) | null = null
  onicegatheringstatechange: (() => void) | null = null

  constructor() {
    FakePeerConnection.instances.push(this)
  }

  createDataChannel() {
    return {} as RTCDataChannel
  }

  async createOffer() {
    return { type: 'offer', sdp: 'v=0' } as RTCSessionDescriptionInit
  }

  async setLocalDescription(desc: RTCSessionDescriptionInit) {
    this.localDescription = desc as RTCSessionDescription
  }

  emitCandidate(candidate: string) {
    this.onicecandidate?.({ candidate: { candidate } })
  }

  completeGathering() {
    this.iceGatheringState = 'complete'
    this.onicecandidate?.({ candidate: null })
    this.onicegatheringstatechange?.()
  }

  close() {
    this.closed = true
  }
}

test('resolveWebrtcHosting filters candidates, keeps winning peer open until close, and aborts others', async (t) => {
  FakePeerConnection.instances = []
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const prevPeer = globalThis.RTCPeerConnection
  const prevLocation = globalThis.location
  t.after(() => {
    globalThis.RTCPeerConnection = prevPeer
    Object.defineProperty(globalThis, 'location', { configurable: true, value: prevLocation })
  })
  globalThis.RTCPeerConnection = FakePeerConnection as unknown as typeof RTCPeerConnection
  Object.defineProperty(globalThis, 'location', {
    configurable: true,
    value: { protocol: 'http:', port: '8080', pathname: '/' },
  })

  const goodHost = '12345678-1234-4123-8123-123456789abc.local'
  const deadHost = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa.local'
  const calls: Array<{ url: string; aborted: boolean }> = []
  t.mock.method(globalThis, 'fetch', (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    const entry = { url, aborted: false }
    calls.push(entry)
    init?.signal?.addEventListener('abort', () => {
      entry.aborted = true
    })
    if (url.includes(goodHost)) {
      return Promise.resolve(
        Response.json({
          url: `itms-services://?action=download-manifest&url=https%3A%2F%2F${goodHost}%3A8443%2Fmanifests%2Fh1.plist`,
        }),
      )
    }
    return new Promise<Response>(() => {})
  })

  const ac = new AbortController()
  const promise = resolveWebrtcHosting('h1', ac.signal)
  const pc = FakePeerConnection.instances[0]!
  await Promise.resolve()

  // Ignored candidates: non-host, non-UUID .local, IP literal.
  pc.emitCandidate('candidate:1 1 udp 2122260223 192.168.1.2 50000 typ srflx')
  pc.emitCandidate('candidate:2 1 udp 2122260223 phone.local 50001 typ host')
  pc.emitCandidate('candidate:3 1 udp 2122260223 127.0.0.1 50002 typ host')
  // Valid candidates (including uppercase duplicate with trailing dot).
  pc.emitCandidate(`candidate:4 1 udp 2122260223 ${deadHost} 50003 typ host`)
  pc.emitCandidate(`candidate:5 1 udp 2122260223 ${goodHost.toUpperCase()}. 50004 typ host`)
  pc.emitCandidate(`candidate:6 1 udp 2122260223 ${goodHost} 50005 typ host`)

  const result = await promise
  assert.ok(result)
  assert.match(result.url, new RegExp(goodHost))
  assert.equal(calls.length, 2)
  assert.equal(calls[0]!.url, `http://${deadHost}:8080/api/hostings/h1/prepare`)
  assert.equal(calls[0]!.aborted, true)
  assert.equal(calls[1]!.url, `http://${goodHost}:8080/api/hostings/h1/prepare`)
  assert.equal(pc.closed, false)

  result.close()
  assert.equal(pc.closed, true)
})

test('resolveWebrtcHosting returns null immediately when gathering completes without a working candidate', async (t) => {
  FakePeerConnection.instances = []
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const prevPeer = globalThis.RTCPeerConnection
  const prevLocation = globalThis.location
  t.after(() => {
    globalThis.RTCPeerConnection = prevPeer
    Object.defineProperty(globalThis, 'location', { configurable: true, value: prevLocation })
  })
  globalThis.RTCPeerConnection = FakePeerConnection as unknown as typeof RTCPeerConnection
  Object.defineProperty(globalThis, 'location', {
    configurable: true,
    value: { protocol: 'http:', port: '8080', pathname: '/' },
  })
  t.mock.method(globalThis, 'fetch', async () => new Response(null, { status: 403 }))

  const ac = new AbortController()
  const promise = resolveWebrtcHosting('h2', ac.signal)
  const pc = FakePeerConnection.instances[0]!
  await Promise.resolve()

  pc.emitCandidate(
    'candidate:1 1 udp 2122260223 bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb.local 50000 typ host',
  )
  await Promise.resolve()
  pc.completeGathering()

  const result = await promise
  assert.equal(result, null)
  assert.equal(pc.closed, true)
})
