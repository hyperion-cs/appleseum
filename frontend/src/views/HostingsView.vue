<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { apiErrorCode } from '../api/errors.ts'
import { api } from '../api/http.ts'
import { minSearchLength, type Hosting, type State } from '../api/types.ts'
import { useAlive } from '../composables/lifetime.ts'
import { useHostings } from '../composables/useHostings.ts'
import { date } from '../i18n/format.ts'
import { t, errorText, useErrorMessage } from '../i18n/index.ts'
import AppArtwork from '../components/AppArtwork.vue'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import DataTable from '../components/DataTable.vue'
import Icon from '../components/Icon.vue'
import ListMenu from '../components/ListMenu.vue'
import MenuButton from '../components/MenuButton.vue'
import MessageDialog from '../components/MessageDialog.vue'
import Modal from '../components/Modal.vue'
import TableRow from '../components/TableRow.vue'
import TableToolbar from '../components/TableToolbar.vue'

const props = defineProps<{ state: State; active: boolean; systemNotice?: boolean }>()
const emit = defineEmits<{ view: [hosting: Hosting]; changed: []; stopped: [ids: string[]] }>()
const alive = useAlive()
const { code: errorCode, message: error } = useErrorMessage()
const hostings = reactive(
  useHostings(
    props,
    { changed: () => emit('changed'), stopped: (ids) => emit('stopped', ids) },
    errorCode,
  ),
)
const viewing = ref(false)
const canViewSelected = computed(() => hostings.selected.size === 1)
const columns = computed(() => [
  { key: 'name', label: t.value.name, class: 'hosting-app' },
  ...(props.state.mode.service
    ? [{ key: 'owner', label: t.value.hostingOwner, class: 'hosting-owner' }]
    : []),
  { key: 'createdAt', label: t.value.hostingStarted, class: 'hosting-created' },
  ...(hostings.compact
    ? [{ key: 'actions', label: '', class: 'hosting-view', sortable: false }]
    : []),
])

async function viewSelected() {
  if (!canViewSelected.value || viewing.value || hostings.stopping) return
  const [id] = [...hostings.selected]
  if (!id) return
  hostings.menu = false
  const row = hostings.rows.find((item) => item.id === id)
  if (row) {
    emit('view', row)
    return
  }
  viewing.value = true
  errorCode.value = ''
  try {
    const current = await api.get<Hosting>('/hostings/' + id)
    if (!alive()) return
    emit('view', current)
  } catch (e) {
    if (alive()) errorCode.value = apiErrorCode(e)
  } finally {
    if (alive()) viewing.value = false
  }
}

function closeDialog() {
  hostings.menu = false
  hostings.confirming = null
  errorCode.value = ''
}

defineExpose({ refresh: hostings.refresh })
</script>

<template>
  <section class="hostings-section" :aria-label="t.activeHostings">
    <DataTable
      :columns="columns"
      :page-size-mode="hostings.automatic ? 'height' : 'fixed'"
      class="hostings-table"
      :aria-label="t.activeHostings"
      :aria-busy="hostings.loading || hostings.selecting"
      :compact="hostings.compact"
      :sort="hostings.sort"
      :direction="hostings.direction"
      :selection="{
        checked: hostings.allSelected,
        partial: hostings.someSelected,
        disabled:
          hostings.stopping ||
          hostings.selecting ||
          (!hostings.page?.total && !hostings.allSelected && !hostings.someSelected),
      }"
      :loading="hostings.loading"
      :empty="!!hostings.page && !hostings.rows.length"
      :empty-text="hostings.query ? t.emptySearch : t.noHostings"
      :pagination="{
        size: hostings.limit,
        total: hostings.page?.total ?? state.hostingCount,
        first: hostings.canFirst,
        previous: hostings.visiblePage?.previous,
        next: hostings.visiblePage?.next,
        disabled: hostings.loading,
      }"
      @sort="hostings.changeSort"
      @toggle-all="hostings.toggleAll"
      @page-size="hostings.choosePageSize"
      @fit-page-size="hostings.fitPageSize"
      @auto-page-size="hostings.autoPageSize"
      @navigate="hostings.navigate"
    >
      <template #toolbar>
        <TableToolbar
          v-model:query="hostings.query"
          :min-search-length="minSearchLength"
          :search-label="t.searchHostings"
          menu
          mobile-menu
          @menu="hostings.menu = true"
        >
          <button
            class="desktop-only"
            :aria-label="t.viewHosting"
            :title="t.viewHosting"
            :disabled="hostings.stopping || viewing || !canViewSelected"
            @click="viewSelected"
          >
            <Icon name="eye" :size="18" />
            <span>{{ t.details }}</span>
          </button>
          <button
            class="hosting-button"
            :aria-label="t.stop"
            :disabled="hostings.stopping || !hostings.selected.size"
            @click="hostings.confirming = [...hostings.selected]"
          >
            <Icon name="stop" :size="18" />
            <span>{{ t.stop }}</span>
            <span v-if="hostings.selected.size">{{ t.countInParens(hostings.selected.size) }}</span>
          </button>
        </TableToolbar>
      </template>
      <template #before>
        <p
          v-if="hostings.backgroundError && !systemNotice && !errorCode"
          class="notice"
          role="alert"
        >
          {{ errorText(hostings.backgroundError) }}
        </p>
      </template>
      <TableRow
        v-for="row in hostings.rows"
        :key="row.id"
        :selection="!hostings.compact"
        :selectable="!hostings.compact"
        activatable
        :selected="!hostings.compact && hostings.selected.has(row.id)"
        :disabled="hostings.stopping"
        :label="row.name"
        @toggle="hostings.toggle(row.id)"
        @activate="emit('view', row)"
      >
        <td class="app-cell">
          <div class="app-summary">
            <AppArtwork :src="row.icon" />
            <div class="hosting-info">
              <strong>{{ row.name }}</strong>
              <span
                v-if="
                  row.count === 1 &&
                  row.items?.[0]?.productId &&
                  row.items[0].bundleName &&
                  row.items[0].bundleName !== row.name
                "
                class="app-meta"
              >
                {{ row.items[0].bundleName }}
              </span>
              <span v-if="row.count > 1" class="muted">{{ t.andMore(row.count - 1) }}</span>
              <span v-if="row.targetAccount" class="app-meta hosting-target-meta">
                {{ row.targetAccount }}
              </span>
              <span v-if="state.mode.service" class="mobile-only app-meta">{{ row.owner }}</span>
              <span class="mobile-only app-meta">{{ date(row.createdAt) }}</span>
            </div>
          </div>
        </td>
        <td v-if="state.mode.service" class="hosting-owner">{{ row.owner }}</td>
        <td class="hosting-created" :title="hostings.compact ? t.hostingStarted : undefined">
          {{ date(row.createdAt) }}
        </td>
        <td v-if="hostings.compact" class="hosting-view">
          <div class="hosting-buttons">
            <button
              class="icon-button"
              :aria-label="t.viewHosting + ' — ' + row.name"
              :title="t.viewHosting"
              @click.stop="emit('view', row)"
            >
              <Icon name="eye" :size="18" />
            </button>
            <button
              class="icon-button hosting-button"
              :disabled="hostings.stopping"
              :aria-label="t.stop + ' — ' + row.name"
              :title="t.stop"
              @click.stop="hostings.confirming = [row.id]"
            >
              <Icon name="stop" :size="18" />
            </button>
          </div>
        </td>
      </TableRow>
    </DataTable>
    <MessageDialog
      v-if="active && errorCode && !hostings.menu && !hostings.confirming"
      :code="errorCode"
      @close="errorCode = ''"
    />
    <Modal v-if="hostings.menu" :title="t.more" @close="closeDialog">
      <ListMenu
        :columns="columns"
        :sort="hostings.sort"
        :direction="hostings.direction"
        :error="error"
        :busy="hostings.stopping || hostings.selecting"
        :searching="!!hostings.query"
        :rows="hostings.page?.total ?? 0"
        :selected="hostings.selected.size"
        @sort="hostings.changeSort"
        @select-all="hostings.selectAll"
        @clear="hostings.clearSelection"
      >
        <MenuButton
          icon="eye"
          class="mobile-only"
          :disabled="hostings.stopping || viewing || !canViewSelected"
          @click="viewSelected"
        >
          {{ t.details }}
        </MenuButton>
      </ListMenu>
    </Modal>
    <ConfirmDialog
      v-if="hostings.confirming"
      :title="hostings.confirming.length === 1 ? t.confirmStopHosting : t.confirmStopHostings"
      :action="t.stop"
      :busy="hostings.stopping"
      :error="errorCode"
      tone="hosting-button"
      icon="stop"
      @close="closeDialog"
      @confirm="hostings.stop"
    >
      <p>{{ t.stopHostingText }}</p>
      <p v-if="hostings.confirming.length > 1">
        {{ t.stop }}: {{ t.itemCount(hostings.confirming.length) }}
      </p>
    </ConfirmDialog>
  </section>
</template>

<style>
.hostings-section {
  min-width: 0;
}
.hostings-section .hosting-app {
  width: auto;
}
.hostings-section .hosting-owner {
  width: 22%;
  overflow-wrap: anywhere;
}
.hostings-section .hosting-created {
  width: 12rem;
}
.hostings-section .hosting-view {
  width: calc(var(--control) + 2 * var(--s3));
}
.hostings-section .hosting-buttons {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: var(--s2);
}
.hostings-section .compact .hosting-view {
  width: calc(2 * var(--control) + var(--s2) + 2 * var(--s3));
}
.hostings-section .hosting-info {
  display: flex;
  flex-direction: column;
  min-width: 0;
  overflow-wrap: anywhere;
}
@media (max-width: 600px) {
  .hostings-section .hosting-owner,
  .hostings-section .hosting-created {
    display: none;
  }
  .hostings-section .hostings-table table:not(.compact) .app-cell {
    grid-column: 2 / -1;
    grid-row: 1;
  }
  .hostings-section .hostings-table table.compact .app-cell {
    grid-column: 2;
    grid-row: 1;
  }
  .hostings-section .hosting-view {
    grid-column: 3;
    grid-row: 1;
  }
  .hostings-section .compact .hosting-view {
    width: auto;
  }
  .hostings-section .actions button > span {
    display: none;
  }
}
</style>
