import { withBase } from './basePath.ts'

export type WebrtcHostingResult = { url: string; close: () => void }

const candidateLimit = 10
const probeTimeoutMs = 3_000
const overallTimeoutMs = 5_000
const webrtcHostPattern = /^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}\.local$/

function parseCandidateHost(raw: string): string {
  const fields = raw.trim().split(/\s+/)
  if (fields[6] !== 'typ' || fields[7] !== 'host') return ''
  const host = (fields[4] ?? '').toLowerCase().replace(/\.$/, '')
  return webrtcHostPattern.test(host) ? host : ''
}

export async function resolveWebrtcHosting(
  hostingId: string,
  signal: AbortSignal,
): Promise<WebrtcHostingResult | null> {
  if (
    signal.aborted ||
    typeof RTCPeerConnection !== 'function' ||
    typeof location === 'undefined' ||
    location.protocol !== 'http:'
  )
    return null

  const pc = new RTCPeerConnection({ iceServers: [] })
  const seen = new Set<string>()
  const probeControllers = new Set<AbortController>()
  let inFlight = 0
  let settled = false
  let overallTimer: ReturnType<typeof setTimeout> | undefined

  const abortProbes = () => {
    for (const ac of probeControllers) ac.abort()
    probeControllers.clear()
  }

  const closePeer = () => {
    try {
      pc.close()
    } catch {}
  }

  return await new Promise<WebrtcHostingResult | null>((resolve) => {
    const finish = (result: WebrtcHostingResult | null) => {
      if (settled) return
      settled = true
      if (overallTimer !== undefined) clearTimeout(overallTimer)
      signal.removeEventListener('abort', onAbort)
      abortProbes()
      if (!result) closePeer()
      resolve(result)
    }

    const maybeFinishEmpty = () => {
      if (pc.iceGatheringState === 'complete' && inFlight === 0) finish(null)
    }

    const onAbort = () => finish(null)
    signal.addEventListener('abort', onAbort, { once: true })

    overallTimer = setTimeout(() => finish(null), overallTimeoutMs)

    const probe = async (host: string) => {
      if (settled || !host || seen.has(host) || seen.size >= candidateLimit) return
      seen.add(host)
      inFlight++
      const ac = new AbortController()
      probeControllers.add(ac)
      const timer = setTimeout(() => ac.abort(), probeTimeoutMs)
      try {
        const port = location.port ? `:${location.port}` : ''
        const res = await fetch(
          `http://${host}${port}${withBase(`/api/hostings/${hostingId}/prepare`)}`,
          {
            method: 'POST',
            credentials: 'omit',
            referrerPolicy: 'no-referrer',
            redirect: 'error',
            signal: ac.signal,
          },
        )
        if (!res.ok || settled) return
        const payload = (await res.json()) as { url?: unknown }
        if (typeof payload.url === 'string' && payload.url !== '' && !settled) {
          finish({ url: payload.url, close: closePeer })
        }
      } catch {
      } finally {
        clearTimeout(timer)
        probeControllers.delete(ac)
        inFlight--
        maybeFinishEmpty()
      }
    }

    const handleCandidateLine = (raw: string) => {
      const host = parseCandidateHost(raw)
      if (host) void probe(host)
    }

    pc.onicecandidate = (event) => {
      if (event.candidate) handleCandidateLine(event.candidate.candidate)
      else maybeFinishEmpty()
    }
    pc.onicegatheringstatechange = () => {
      for (const line of (pc.localDescription?.sdp ?? '').split('\n')) {
        if (line.startsWith('a=candidate:')) handleCandidateLine(line)
      }
      maybeFinishEmpty()
    }

    try {
      pc.createDataChannel('local')
      void pc
        .createOffer()
        .then((offer) => pc.setLocalDescription(offer))
        .then(() => maybeFinishEmpty())
        .catch(() => finish(null))
    } catch {
      finish(null)
    }
  })
}
