<script setup lang="ts">
import { computed } from 'vue'
import { tagColorClass } from '../api/tagColors.ts'
import type { StoreCatalogItem } from '../api/types.ts'
import { bytes, formatVersion, purchaseDate } from '../i18n/format.ts'
import { t } from '../i18n/index.ts'
import AppCell from './AppCell.vue'
import Icon from './Icon.vue'
import TableRow from './TableRow.vue'

const props = defineProps<{ row: StoreCatalogItem; marked: boolean; busy: boolean }>()
defineEmits<{ toggle: []; activate: [] }>()

const version = computed(() => formatVersion(props.row.version, props.row.minimumOs, ''))
const moreVersions = computed(() =>
  props.row.versionCount > 1 ? t.value.moreVersions(props.row.versionCount - 1) : '',
)
const releasedLabel = computed(() =>
  props.row.releasedAt ? purchaseDate(props.row.releasedAt) : '',
)
const mobileVersionLine = computed(() =>
  [version.value, releasedLabel.value, moreVersions.value].filter(Boolean).join(' '),
)
</script>

<template>
  <TableRow
    selection
    selectable
    activatable
    :selected="marked"
    :disabled="busy"
    :label="row.name"
    @toggle="$emit('toggle')"
    @activate="$emit('activate')"
  >
    <AppCell :app="row">
      <div v-if="row.tags.length || row.inLibrary" class="store-tag-list row-tag-list">
        <span
          v-for="tag in row.tags"
          :key="tag.id"
          class="badge store-tag-badge"
          :class="tagColorClass(tag.color)"
        >
          {{ tag.name }}
        </span>
        <span
          v-if="row.inLibrary"
          class="badge downloaded-badge"
          :title="t.downloaded"
          :aria-label="t.downloaded"
        >
          <Icon name="download" :size="14" />
          {{ t.downloaded }}
        </span>
      </div>
    </AppCell>
    <td class="detail-cell version-cell">
      <div class="desktop-only">
        <span>{{ version }}</span>
        <small v-if="moreVersions" class="version-more">{{ moreVersions }}</small>
      </div>
      <span v-if="mobileVersionLine" class="mobile-only">{{ mobileVersionLine }}</span>
    </td>
    <td class="detail-cell size-cell">
      {{ row.size > 0 ? bytes(row.size) : t.noValue }}
    </td>
    <td class="detail-cell purchased-cell">
      {{ releasedLabel || t.noValue }}
    </td>
  </TableRow>
</template>

<style scoped>
.row-tag-list {
  margin-top: var(--s1);
}
.version-cell .version-more {
  display: block;
  color: var(--muted);
  font-size: var(--xs);
}
</style>
