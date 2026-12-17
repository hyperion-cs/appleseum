export function createMultiTap(
  requiredTaps: number,
  windowMs: number,
  onTrigger: () => void,
  now: () => number = () => Date.now(),
) {
  let count = 0
  let lastTap = 0

  function tap() {
    const at = now()
    if (count > 0 && at - lastTap > windowMs) {
      count = 0
    }
    count++
    lastTap = at
    if (count >= requiredTaps) {
      count = 0
      lastTap = 0
      onTrigger()
    }
  }

  function reset() {
    count = 0
    lastTap = 0
  }

  return { tap, reset }
}
