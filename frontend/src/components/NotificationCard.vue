<script setup lang="ts">
import { computed, onScopeDispose, ref, watch } from 'vue'
import { notifications, type AppNotification } from '../composables/notifications.ts'
import { t } from '../i18n/index.ts'
import Icon from './Icon.vue'

const swipeStartThresholdPx = 6
const swipeDismissFraction = 0.15
const swipeExitMs = 150

const props = defineProps<{ item: AppNotification }>()

const card = ref<HTMLElement>()
const dragging = ref(false)
const hovered = ref(false)
const dismissing = ref(false)
const offsetX = ref(0)
const cardWidth = ref(0)
const secondsLeft = ref(
  props.item.durationMs !== null ? Math.max(1, Math.ceil(props.item.durationMs / 1_000)) : 0,
)

let pointerActive = false
let pointerId: number | null = null
let startX = 0
let closed = false
let tickTimer: ReturnType<typeof setInterval> | undefined
let exitTimer: ReturnType<typeof setTimeout> | undefined

function stopTimer() {
  if (tickTimer !== undefined) {
    clearInterval(tickTimer)
    tickTimer = undefined
  }
}

function dismiss(byUser: boolean) {
  if (closed) return
  closed = true
  stopTimer()
  if (exitTimer !== undefined) {
    clearTimeout(exitTimer)
    exitTimer = undefined
  }
  notifications.remove(props.item.id)
  if (byUser) props.item.onDismiss?.()
}

function startTimer() {
  stopTimer()
  if (props.item.durationMs === null || closed || dismissing.value) return
  secondsLeft.value = Math.max(1, Math.ceil(props.item.durationMs / 1_000))
  tickTimer = setInterval(() => {
    if (secondsLeft.value <= 1) {
      secondsLeft.value = 0
      dismiss(false)
      return
    }
    secondsLeft.value -= 1
  }, 1_000)
}

watch(
  () => [props.item.durationMs, dragging.value, hovered.value] as const,
  ([duration, isDragging, isHovered]) => {
    if (duration === null || isDragging || isHovered) stopTimer()
    else startTimer()
  },
  { immediate: true },
)

const opacity = computed(() => {
  if (cardWidth.value <= 0) return 1
  return Math.max(0, 1 - Math.abs(offsetX.value) / cardWidth.value)
})

const cardStyle = computed(() =>
  dragging.value || dismissing.value || offsetX.value !== 0
    ? {
        transform: `translateX(${offsetX.value}px)`,
        opacity: String(opacity.value),
      }
    : undefined,
)

function onPointerHover(event: PointerEvent, enter: boolean) {
  if (event.pointerType === 'mouse') hovered.value = enter
}

function onPointerDown(event: PointerEvent) {
  if (dismissing.value || closed || event.button !== 0) return
  if ((event.target as Element | null)?.closest('button, a, input')) return
  pointerActive = true
  pointerId = event.pointerId
  startX = event.clientX
  cardWidth.value = card.value?.offsetWidth ?? 0
}

function onPointerMove(event: PointerEvent) {
  if (!pointerActive || event.pointerId !== pointerId || dismissing.value) return
  const dx = event.clientX - startX
  if (!dragging.value) {
    if (Math.abs(dx) <= swipeStartThresholdPx) return
    dragging.value = true
    card.value?.setPointerCapture?.(event.pointerId)
  }
  offsetX.value = dx
}

function finishSwipe(event: PointerEvent) {
  if (!pointerActive || event.pointerId !== pointerId) return
  pointerActive = false
  const wasDragging = dragging.value
  dragging.value = false
  if (card.value?.hasPointerCapture?.(event.pointerId)) {
    card.value.releasePointerCapture(event.pointerId)
  }
  pointerId = null
  if (!wasDragging || dismissing.value) return
  const width = cardWidth.value
  if (width > 0 && Math.abs(offsetX.value) > width * swipeDismissFraction) {
    dismissing.value = true
    stopTimer()
    offsetX.value = Math.sign(offsetX.value) * width
    exitTimer = setTimeout(() => dismiss(true), swipeExitMs)
  } else {
    offsetX.value = 0
  }
}

onScopeDispose(() => {
  stopTimer()
  if (exitTimer !== undefined) clearTimeout(exitTimer)
})
</script>
<template>
  <div
    ref="card"
    class="notification-card"
    :class="[
      `notification-${item.kind}`,
      { 'notification-dragging': dragging, 'notification-swiping-out': dismissing },
    ]"
    :style="cardStyle"
    :role="item.kind === 'error' ? 'alert' : 'status'"
    aria-atomic="true"
    @pointerenter="onPointerHover($event, true)"
    @pointerleave="onPointerHover($event, false)"
    @pointerdown="onPointerDown"
    @pointermove="onPointerMove"
    @pointerup="finishSwipe"
    @pointercancel="finishSwipe"
  >
    <span class="notification-dot" aria-hidden="true"></span>
    <span class="notification-text">{{ item.text }}</span>
    <button
      v-if="item.action"
      type="button"
      class="notification-action"
      @click="item.action.onClick()"
    >
      {{ item.action.label }}
    </button>
    <span v-if="item.durationMs !== null" class="notification-timer tabular" aria-hidden="true">
      {{ t.secondsShort(secondsLeft) }}
    </span>
    <button type="button" class="notification-close" :aria-label="t.close" @click="dismiss(true)">
      <Icon name="close" :size="14" />
    </button>
  </div>
</template>
<style scoped>
.notification-card {
  --notif-accent: var(--accent);
  pointer-events: auto;
  display: flex;
  align-items: center;
  gap: var(--s2);
  width: fit-content;
  min-width: 260px;
  max-width: min(380px, calc(100vw - var(--s8)));
  margin-top: var(--s2);
  padding: 10px 8px 10px 12px;
  border-radius: 14px;
  background: var(--surface);
  border: 1px solid color-mix(in srgb, var(--notif-accent) 60%, transparent);
  box-shadow: var(--shadow);
  touch-action: pan-y;
  user-select: none;
  transition:
    transform 180ms ease,
    opacity 180ms ease;
}
.notification-dragging {
  transition: none;
}
.notification-swiping-out {
  transition:
    transform 150ms ease,
    opacity 150ms ease;
}
.notification-info {
  --notif-accent: var(--accent);
}
.notification-success {
  --notif-accent: var(--success);
}
.notification-warning {
  --notif-accent: var(--warning);
}
.notification-error {
  --notif-accent: var(--danger);
}
.notification-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--notif-accent);
  flex-shrink: 0;
}
.notification-text {
  flex: 1;
  min-width: 0;
  font-size: var(--sm);
  line-height: 1.4;
  color: var(--text);
  overflow-wrap: anywhere;
}
.notification-action {
  min-height: 28px;
  padding: 4px 10px;
  font-size: var(--xs);
  border-color: color-mix(in srgb, var(--notif-accent) 45%, transparent);
  flex-shrink: 0;
}
.notification-timer {
  font-size: var(--xs);
  color: var(--muted);
  flex-shrink: 0;
}
.notification-close {
  width: 28px;
  min-height: 28px;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--muted);
  flex-shrink: 0;
}
.notification-close:not(:disabled):hover {
  background: var(--soft);
  color: var(--text);
}
@media (max-width: 600px) {
  .notification-card {
    width: min(92vw, 420px);
    min-width: 0;
    max-width: none;
  }
}
</style>
