import type { State } from './types.ts'
import { ApiError } from './errors.ts'
import { base64Url, browserStorage } from '../platform/browser.ts'

const storageKey = 'appleseum.sessionKey'
const keyPattern = /^[A-Za-z0-9_-]{43}$/

function stored<T>(access: () => T) {
  try {
    return access()
  } catch {
    throw new ApiError('browser_storage_unavailable')
  }
}

function readKey() {
  const saved = stored(() => browserStorage.getItem(storageKey)) ?? ''
  return keyPattern.test(saved) ? saved : ''
}

function peekStoredKey(): string {
  try {
    const saved = browserStorage.getItem(storageKey) ?? ''
    if (keyPattern.test(saved)) return saved
  } catch {}
  return ''
}

function createKey() {
  const key = base64Url(crypto.getRandomValues(new Uint8Array(32)))
  stored(() => browserStorage.setItem(storageKey, key))
  return key
}

export const credentials = {
  csrf: '',
  modeKnown: false,
  public: false,
  service: false,
  key: '',

  reset() {
    this.key = ''
    try {
      browserStorage.removeItem(storageKey)
    } catch {}
  },

  accept(value: State) {
    this.modeKnown = true
    this.csrf = value.csrf
    this.public = value.mode.public
    this.service = value.mode.service
    if ((value.mode.public || value.mode.reverseProxy) && location.protocol !== 'https:')
      throw new ApiError('https_required')
    if (!value.mode.public) {
      this.key = ''
      return true
    }
    if (value.mode.service) {
      this.reset()
      return true
    }
    const found = readKey()
    if (value.sessionLocked || (value.account && !found)) return false
    this.key = found || createKey()
    return true
  },

  headers(path: string): Record<string, string> {
    const route = path.split('?')[0]!
    const activeKey = this.key || peekStoredKey()
    const sendKey = (!this.modeKnown || this.public) && !this.service && route !== '/health'
    return {
      'X-CSRF-Token': this.csrf,
      ...(sendKey && activeKey ? { 'X-Session-Key': activeKey } : {}),
    }
  },
}
