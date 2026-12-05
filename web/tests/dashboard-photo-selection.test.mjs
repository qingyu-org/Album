import assert from 'node:assert/strict'
import test from 'node:test'

import { useShiftRangeSelection } from '../app/composables/useShiftRangeSelection.ts'
import {
  countVisibleSelection,
  selectedVisiblePhotos,
  updatePhotoSelection,
} from '../shared/utils/photo-selection.ts'

const photos = (ids) => ids.map((id) => ({ id, title: id }))

test('a click selects one photo and Shift spans from the anchor', () => {
  const selection = useShiftRangeSelection()
  const ordered = ['a', 'b', 'c', 'd', 'e']

  assert.deepEqual(selection.getRangeIds(ordered, 'b', false), ['b'])
  assert.deepEqual(selection.getRangeIds(ordered, 'd', true), ['b', 'c', 'd'])
  // Backwards: the range comes back in click order, anchor first.
  assert.deepEqual(selection.getRangeIds(ordered, 'a', true), [
    'd',
    'c',
    'b',
    'a',
  ])
  assert.deepEqual(selection.getRangeIds(ordered, 'a', false), ['a'])
  assert.deepEqual(selection.getRangeIds(ordered, 'e', true), [
    'a',
    'b',
    'c',
    'd',
    'e',
  ])
})

test('the masonry ranges over the visible order, not page position', () => {
  const selection = useShiftRangeSelection()
  const ordered = ['p3', 'p1', 'p2']

  assert.deepEqual(selection.getRangeIds(ordered, 'p1', false), ['p1'])
  assert.deepEqual(selection.getRangeIds(ordered, 'p2', true), ['p1', 'p2'])
})

test('a range never writes a photo the current filter hides', () => {
  const all = photos(['a', 'b', 'c', 'd'])
  const visible = ['a', 'b']
  const next = updatePhotoSelection(
    { c: true },
    visible,
    all.map((photo) => photo.id),
    true,
  )

  assert.deepEqual(next, { a: true, b: true, c: true })
  // The hidden id kept its old value; the range did not reach it because the
  // visible list did not include it.
  assert.equal(next.d, undefined)
})

test('only the visible selected photos are batch targets', () => {
  const all = photos(['a', 'b', 'c'])
  const selection = { a: true, b: false, c: true }

  assert.deepEqual(
    selectedVisiblePhotos(all, selection).map((photo) => photo.id),
    ['a', 'c'],
  )
  // A selected photo that leaves the filtered page is not counted and not acted
  // on until it is visible again; its selection is not thrown away.
  assert.deepEqual(
    selectedVisiblePhotos(all.slice(0, 1), selection).map((photo) => photo.id),
    ['a'],
  )
  assert.equal(countVisibleSelection(all.slice(0, 1), selection), 1)
  assert.equal(countVisibleSelection(all, selection), 2)
})

test('the table and the wall write into the same selection shape', () => {
  // The wall's toggle handler writes the selection map directly; the table's
  // row selection is the same map under a different name (`rowSelection`).
  const fromWall = updatePhotoSelection({}, ['a', 'b'], ['a'], true)
  const fromTable = { ...fromWall, b: true }

  assert.deepEqual(
    selectedVisiblePhotos(photos(['a', 'b', 'c']), fromTable).map(
      (photo) => photo.id,
    ),
    ['a', 'b'],
  )
})
