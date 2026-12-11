import './httpEnvironment.ts'
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { effectScope, ref } from 'vue'
import { matchesSearch } from '../src/api/searchNorm.ts'
import { useClientTable } from '../src/composables/useClientTable.ts'

interface Item {
  id: string
  name: string
}

test('useClientTable clears hidden selections when toggling all under active search', () => {
  const scope = effectScope()
  try {
    scope.run(() => {
      const items = ref<Item[]>([
        { id: 'a', name: 'Alpha' },
        { id: 'b', name: 'Beta' },
      ])
      const table = useClientTable({
        items: () => items.value,
        getId: (item) => item.id,
        pageSizeKey: 'storeApps',
        filter: (item, q) => matchesSearch([item.name], q),
      })

      table.toggle('a')
      assert.deepEqual([...table.selected.value], ['a'])
      assert.equal(table.allFilteredSelected.value, false)
      assert.equal(table.someFilteredSelected.value, true)

      // Search hides 'a' and shows only 'b'. Header checkbox stays partial and clears everything.
      table.query.value = 'Beta'
      assert.equal(table.filtered.value.length, 1)
      assert.equal(table.allFilteredSelected.value, false)
      assert.equal(table.someFilteredSelected.value, true)

      table.toggleAll()
      assert.equal(table.selected.value.size, 0)
      assert.equal(table.someFilteredSelected.value, false)

      // Select hidden 'a', then search for 'zzz' (0 matching rows): toggleAll still clears 'a'.
      table.query.value = ''
      table.toggle('a')
      table.query.value = 'zzzz'
      assert.equal(table.filtered.value.length, 0)
      assert.equal(table.someFilteredSelected.value, true)
      table.toggleAll()
      assert.equal(table.selected.value.size, 0)
    })
  } finally {
    scope.stop()
  }
})

test('useClientTable enforces single selection when single is true', () => {
  const scope = effectScope()
  try {
    scope.run(() => {
      const items = ref<Item[]>([
        { id: 'a', name: 'Alpha' },
        { id: 'b', name: 'Beta' },
      ])
      const table = useClientTable({
        items: () => items.value,
        getId: (item) => item.id,
        pageSizeKey: 'storePickProducts',
        single: true,
      })

      table.toggle('a')
      assert.deepEqual([...table.selected.value], ['a'])
      table.toggle('b')
      assert.deepEqual([...table.selected.value], ['b'])
      table.toggle('b')
      assert.equal(table.selected.value.size, 0)

      table.toggleAll()
      assert.equal(table.selected.value.size, 0)

      table.toggle('a')
      table.toggleAll()
      assert.equal(table.selected.value.size, 0)
    })
  } finally {
    scope.stop()
  }
})
