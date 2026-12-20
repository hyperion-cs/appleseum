import { shallowReactive } from 'vue'

export type NotificationKind = 'info' | 'success' | 'warning' | 'error'

export interface NotificationAction {
  label: string
  onClick: () => void
}

export interface NotificationOptions {
  text: string
  kind?: NotificationKind
  durationMs?: number | null
  slot?: string
  action?: NotificationAction
  onDismiss?: () => void
}

export interface AppNotification {
  id: number
  text: string
  kind: NotificationKind
  durationMs: number | null
  slot?: string
  action?: NotificationAction
  onDismiss?: () => void
}

export const defaultNotificationDurationMs = 5_000
const maxNotificationStack = 4

const items = shallowReactive<AppNotification[]>([])
let nextId = 0

function clear(slot: string) {
  for (let i = items.length - 1; i >= 0; i--) {
    if (items[i]!.slot === slot) items.splice(i, 1)
  }
}

function remove(id: number) {
  const index = items.findIndex((item) => item.id === id)
  if (index >= 0) items.splice(index, 1)
}

function push(options: NotificationOptions): number {
  if (options.slot !== undefined) clear(options.slot)
  const id = ++nextId
  items.push({
    id,
    text: options.text,
    kind: options.kind ?? 'info',
    durationMs:
      options.durationMs === undefined ? defaultNotificationDurationMs : options.durationMs,
    slot: options.slot,
    action: options.action,
    onDismiss: options.onDismiss,
  })
  while (items.length > maxNotificationStack) {
    const timedIndex = items.findIndex((item) => item.durationMs !== null)
    items.splice(timedIndex >= 0 ? timedIndex : 0, 1)
  }
  return id
}

function clearAll() {
  items.splice(0, items.length)
}

export const notifications = {
  items,
  push,
  remove,
  clear,
  clearAll,
}
