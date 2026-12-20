<script setup lang="ts">
import { notifications } from '../composables/notifications.ts'
import NotificationCard from './NotificationCard.vue'
</script>
<template>
  <Teleport to="body">
    <div class="notification-host">
      <TransitionGroup name="notification" tag="div" class="notification-stack">
        <NotificationCard v-for="item in notifications.items" :key="item.id" :item="item" />
      </TransitionGroup>
    </div>
  </Teleport>
</template>
<style scoped>
.notification-host {
  position: fixed;
  left: 0;
  right: 0;
  bottom: max(var(--s4), env(safe-area-inset-bottom));
  z-index: 50;
  pointer-events: none;
  display: flex;
  justify-content: center;
  padding: 0 var(--s4);
}
.notification-stack {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  width: 100%;
}
.notification-enter-active {
  transition:
    opacity 200ms ease,
    transform 250ms ease;
}
.notification-leave-active {
  transition:
    opacity 180ms ease,
    transform 200ms ease;
}
.notification-enter-from,
.notification-leave-to {
  opacity: 0;
  transform: translateY(16px);
}
@media (max-width: 600px) {
  .notification-host {
    padding: 0 var(--s3);
  }
  .notification-stack {
    align-items: center;
  }
}
</style>
