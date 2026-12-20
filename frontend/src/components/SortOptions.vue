<script setup lang="ts">
import { computed } from 'vue'
import { isFixedSort } from '../api/pagination.ts'
import { t } from '../i18n/index.ts'
import MenuButton from './MenuButton.vue'
import type { SortOption, TableColumn } from './table.ts'

const props = withDefaults(
  defineProps<{
    columns: readonly TableColumn[]
    extraSorts?: readonly SortOption[]
    sort: string
    direction: string
  }>(),
  { extraSorts: () => [] },
)
defineEmits<{ change: [key: string] }>()

const options = computed(() => [
  ...props.extraSorts.map((option) => ({ ...option, mobileOnly: false })),
  ...props.columns
    .filter((column) => column.sortable !== false)
    .map((column) => ({ key: column.key, label: column.label, mobileOnly: true })),
])
</script>

<template>
  <fieldset class="sort-options">
    <legend>{{ t.sort }}</legend>
    <MenuButton
      v-for="option in options"
      :key="option.key"
      :class="{ 'mobile-only': option.mobileOnly, chosen: sort === option.key }"
      @click="$emit('change', option.key)"
    >
      <span>{{ option.label }}</span>
      <span v-if="!isFixedSort(option.key) && sort === option.key" class="sort-direction">
        {{ direction === 'asc' ? t.ascending : t.descending }}
      </span>
    </MenuButton>
  </fieldset>
</template>

<style scoped>
.sort-options {
  border: 0;
  padding: 0;
  margin: 0;
  display: flex;
  flex-direction: column;
  gap: var(--s2);
}
.sort-options legend {
  color: var(--muted);
  font-size: var(--sm);
  padding: 0 0 var(--s2);
}
.sort-options .chosen {
  background: var(--selected);
}
.sort-direction {
  color: var(--muted);
  font-size: var(--xs);
}
</style>
