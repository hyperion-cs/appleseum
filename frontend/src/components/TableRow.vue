<script setup lang="ts">
import { onBeforeUnmount } from 'vue'
import Icon from './Icon.vue'
import { rowActivator } from './rowActivation.ts'

const props = defineProps<{
  selection?: boolean
  selectable?: boolean
  activatable?: boolean
  selected?: boolean
  disabled?: boolean
  label?: string
}>()
const emit = defineEmits<{ toggle: []; activate: [] }>()

const rowKey = {}
onBeforeUnmount(() => rowActivator.cancel(rowKey))

const stamp = (e: MouseEvent) => (e.timeStamp > 0 ? e.timeStamp : performance.now())
const interactive = (e: MouseEvent) =>
  Boolean((e.target as Element | null)?.closest('button, a, input, label'))

function activate() {
  window.getSelection()?.removeAllRanges()
  emit('activate')
}

function onRowClick(event: MouseEvent) {
  if (props.disabled) return
  if (interactive(event)) return rowActivator.cancel()
  if (props.selectable) emit('toggle')
  if (!props.activatable) return rowActivator.cancel()
  if (rowActivator.click(rowKey, stamp(event))) activate()
}

function onRowDblClick(event: MouseEvent) {
  if (props.disabled || !props.activatable) return
  if (interactive(event)) return rowActivator.cancel()
  if (rowActivator.dblclick(stamp(event))) activate()
}
</script>

<template>
  <tr
    :class="{ selected, selectable: selectable || activatable }"
    @pointerdown="rowActivator.pointer($event.pointerType)"
    @click="onRowClick"
    @dblclick="onRowDblClick"
  >
    <td v-if="selection" class="check-col">
      <button
        v-if="selectable"
        class="checkbox"
        role="checkbox"
        :aria-label="label"
        :aria-checked="!!selected"
        :class="{ checked: selected }"
        :disabled="disabled"
        @click.stop="(rowActivator.cancel(), emit('toggle'))"
        @dblclick.stop
      >
        <Icon v-if="selected" name="check" :size="14" />
      </button>
    </td>
    <slot />
  </tr>
</template>
