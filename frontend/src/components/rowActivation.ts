export const doubleTapMs = 400

// Tracks row double-taps across mounted TableRow instances. Safari's click
// carries no pointerType, so touch/pen vs. mouse is remembered from pointerdown.
export function createRowActivator(windowMs = doubleTapMs) {
  let tap: { key: object; at: number } | null = null
  let activatedAt = -Infinity
  let pointerType = ''

  return {
    pointer(type: string) {
      pointerType = type
    },
    cancel(key?: object) {
      if (!key || tap?.key === key) tap = null
    },
    click(key: object, now: number): boolean {
      if (pointerType !== 'touch' && pointerType !== 'pen') {
        tap = null
        return false
      }
      if (tap?.key === key && now - tap.at <= windowMs) {
        tap = null
        activatedAt = now
        return true
      }
      tap = { key, at: now }
      return false
    },
    dblclick(now: number): boolean {
      if (now - activatedAt <= windowMs) return false
      tap = null
      return true
    },
  }
}

export const rowActivator = createRowActivator()
