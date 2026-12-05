<script setup lang="ts">
import AppArtwork from './AppArtwork.vue'

defineProps<{ name: string; icon?: string }>()
</script>

<template>
  <div class="modal-app-header">
    <AppArtwork :src="icon" class="modal-app-icon" />
    <strong class="modal-app-name">{{ name }}</strong>
  </div>
</template>

<style scoped>
.modal-app-header {
  display: flex;
  align-items: center;
  gap: var(--s2);
  min-width: 0;
}
.modal-app-icon {
  width: 28px;
  height: 28px;
  border-radius: 7px;
  flex-shrink: 0;
}
.modal-app-icon :deep(svg) {
  width: 16px;
  height: 16px;
}
.modal-app-name {
  font-size: var(--sm);
  overflow-wrap: anywhere;
}
</style>
