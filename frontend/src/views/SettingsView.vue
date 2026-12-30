<script setup lang="ts">
import type { State } from '../api/types.ts'
import DevicesSection from './DevicesSection.vue'
import DrmKeyringSection from './DrmKeyringSection.vue'

defineProps<{ state: State }>()
const emit = defineEmits<{ changed: []; reauth: [] }>()
</script>

<template>
  <main class="workspace settings-panel">
    <DevicesSection :state="state" @changed="emit('changed')" @reauth="emit('reauth')" />
    <DrmKeyringSection v-if="!state.mode.public || state.account" :state="state" />
  </main>
</template>

<style>
.settings-panel .panel {
  padding: var(--s4);
}
</style>
