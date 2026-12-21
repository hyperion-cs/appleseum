import { computed, onScopeDispose, ref, shallowRef } from 'vue'
import { useTimeoutFn } from '@vueuse/core'
import { apiErrorCode } from '../api/errors.ts'
import { api } from '../api/http.ts'
import type { InstallationProgress, InstallationStage } from '../api/types.ts'
import { installationLink, installationTrace } from '../platform/installation.ts'
import { useAlive } from './lifetime.ts'

const pollIntervalMs = 1_000
const warningDelayMs = 10_000
// Consecutive failed reads before the status counts as unavailable.
const maxPollFailures = 3

// The dialog observes either an explicit tap on Install or passively watches a
// QR or copied link until the device requests the manifest.
export function useInstallation(
  hostingId: () => string,
  onEnded?: () => void,
  onAutoStopped?: () => void,
) {
  const alive = useAlive()
  const requested = ref(false)
  const activated = ref(false)
  const observing = ref(false)
  const visible = computed(() => requested.value || activated.value)
  const delayed = ref(false)
  const failures = ref(0)
  const expired = ref(false)
  const progress = shallowRef<InstallationProgress | null>(null)
  let trace = ''
  let passive = false
  let standby = false
  let standbyFailures = 0
  let initialObservePoll = false
  let ignoredTerminalTrace = ''
  let controller: AbortController | undefined
  const isTerminal = (value: InstallationStage) => value === 'complete' || value === 'failed'
  const isIgnoredTerminal = (next: InstallationProgress) =>
    Boolean(next.trace && next.trace === ignoredTerminalTrace && isTerminal(next.stage))
  function clearObserveState() {
    initialObservePoll = false
    ignoredTerminalTrace = ''
  }
  function handleAmbiguous() {
    initialObservePoll = true
    ignoredTerminalTrace = ''
    failures.value = 0
    activated.value = false
    progress.value = null
    delayed.value = expired.value = false
    warningTimer.stop()
  }
  function restartWarningTimer(nextStage: InstallationStage) {
    delayed.value = false
    warningTimer.stop()
    if (!isTerminal(nextStage)) warningTimer.start()
  }
  const warningTimer = useTimeoutFn(() => (delayed.value = true), warningDelayMs, {
    immediate: false,
  })
  const poll = useTimeoutFn(() => void refresh(), pollIntervalMs, { immediate: false })

  const stage = computed(() => progress.value?.stage ?? 'waiting')
  // An error ends observation and remains visible in the installation status block.
  const error = computed(() => {
    if (passive && !activated.value) return ''
    if (stage.value === 'complete') return ''
    if (stage.value === 'failed') return 'installation_manifest_failed'
    if (expired.value) return 'installation_status_expired'
    if (failures.value >= maxPollFailures) return 'installation_status_unavailable'
    return ''
  })
  // A warning is a delay the device may still recover from; observation goes on.
  const warning = computed(() => {
    if (error.value) return ''
    if (stage.value === 'interrupted') return 'installation_interrupted'
    if (!delayed.value) return ''
    if (stage.value === 'waiting') return 'installation_no_manifest'
    if (stage.value === 'manifest' || stage.value === 'waitingIpa') return 'installation_no_ipa'
    return ''
  })

  async function refresh() {
    const attempt = trace
    const id = hostingId()
    if (!id || !attempt) return
    const pending = new AbortController()
    controller = pending
    try {
      const suffix = passive || standby ? '?observe=1' : ''
      const next = await api.get<InstallationProgress>(
        `/hostings/${id}/progress/${attempt}${suffix}`,
        pending.signal,
      )
      if (!alive() || trace !== attempt || hostingId() !== id) return
      if (standby) {
        standbyFailures = 0
        if (next.stage === 'waiting' || isIgnoredTerminal(next)) return
        standby = false
        passive = true
        clearObserveState()
        requested.value = false
        activated.value = true
        delayed.value = expired.value = false
        failures.value = 0
        progress.value = next
        if (!isTerminal(next.stage)) warningTimer.start()
      } else if (passive && next.ambiguous) {
        handleAmbiguous()
        return
      } else {
        failures.value = 0
        if (passive && initialObservePoll) {
          initialObservePoll = false
          if (!next.autoStopped && isTerminal(next.stage) && next.trace && next.trace !== attempt) {
            ignoredTerminalTrace = next.trace
            return
          }
        }
        if (passive && !activated.value && isIgnoredTerminal(next)) return
        if (passive && next.trace && next.trace === ignoredTerminalTrace && !isTerminal(next.stage))
          ignoredTerminalTrace = ''
        const traceChanged =
          passive &&
          Boolean(next.trace && progress.value?.trace && next.trace !== progress.value.trace)
        if (passive && !activated.value && next.stage !== 'waiting') {
          activated.value = true
          restartWarningTimer(next.stage)
        } else if (traceChanged) {
          restartWarningTimer(next.stage)
        }
        // The server forgets an idle attempt; that must not erase what was seen here.
        if (next.stage === 'waiting' && progress.value && progress.value.stage !== 'waiting')
          expired.value = true
        else progress.value = next
      }
      if (next.stage === 'complete' && next.autoStopped) {
        stop()
        onAutoStopped?.()
      }
    } catch (e) {
      if (!alive() || trace !== attempt || hostingId() !== id) return
      if (['not_found', 'sign_in_required'].includes(apiErrorCode(e, ''))) {
        stop()
        onEnded?.()
        return
      }
      if (standby) standbyFailures++
      else failures.value++
    } finally {
      if (alive() && trace === attempt && hostingId() === id) {
        if (standby) {
          if (standbyFailures >= maxPollFailures) stop()
          else poll.start()
        } else if (
          stage.value === 'complete' ||
          error.value ||
          (passive && !activated.value && failures.value >= maxPollFailures)
        )
          stop()
        else poll.start()
      }
    }
  }

  function start(source: string, lang?: string) {
    const next = installationTrace()
    const link = installationLink(source, next, lang)
    controller?.abort()
    poll.stop()
    warningTimer.stop()
    trace = next
    observing.value = true
    passive = false
    standby = false
    standbyFailures = 0
    clearObserveState()
    activated.value = false
    progress.value = null
    requested.value = true
    delayed.value = expired.value = false
    failures.value = 0
    warningTimer.start()
    void refresh()
    return link
  }

  function observe(source: string, traceId: string, preserve = false) {
    const link = installationLink(source, traceId)
    if (link === source) return source
    if (!preserve && (requested.value || (passive && observing.value && trace === traceId)))
      return link
    controller?.abort()
    poll.stop()
    warningTimer.stop()
    trace = traceId
    observing.value = true
    if (preserve) {
      standby = true
      standbyFailures = 0
      initialObservePoll = false
      ignoredTerminalTrace =
        progress.value && isTerminal(progress.value.stage) ? (progress.value.trace ?? '') : ''
      poll.start()
      return link
    }
    passive = true
    standby = false
    standbyFailures = 0
    clearObserveState()
    initialObservePoll = true
    activated.value = false
    requested.value = false
    progress.value = null
    delayed.value = expired.value = false
    failures.value = 0
    void refresh()
    return link
  }

  function stop() {
    trace = ''
    observing.value = false
    standby = false
    standbyFailures = 0
    clearObserveState()
    controller?.abort()
    poll.stop()
    warningTimer.stop()
  }

  function reset() {
    stop()
    passive = false
    requested.value = false
    activated.value = false
    delayed.value = false
    failures.value = 0
    expired.value = false
    progress.value = null
  }

  onScopeDispose(stop)
  return {
    start,
    observe,
    stop,
    reset,
    observing,
    requested,
    visible,
    progress,
    stage,
    warning,
    error,
  }
}
