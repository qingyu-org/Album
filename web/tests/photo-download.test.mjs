import assert from 'node:assert/strict'
import test from 'node:test'

import {
  photoDownloadExtension,
  photoDownloadUrl,
} from '../shared/utils/photo-download.ts'

test('the original download address carries the photo revision', () => {
  assert.equal(
    photoDownloadUrl({
      storageKey: 'photos/wall.jxl',
      originalUrl: '/image/photos/wall.jxl.jpeg',
      lastModified: '2026-12-05T10:00:00Z',
    }),
    '/image/photos/wall.jxl?v=2026-12-05T10%3A00%3A00Z',
  )
})

test('a row without a timestamp falls back to its size', () => {
  assert.equal(
    photoDownloadUrl({
      storageKey: '/photos/wall.jpg',
      originalUrl: '',
      fileSize: 2048,
    }),
    '/image/photos/wall.jpg?v=2048',
  )
})

test('a row without a stored key keeps its display address', () => {
  assert.equal(
    photoDownloadUrl({ storageKey: '', originalUrl: '/storage/a.jpg' }),
    '/storage/a.jpg',
  )
  assert.equal(
    photoDownloadUrl({ storageKey: null, originalUrl: null }),
    undefined,
  )
})

test('the saved name keeps the stored original extension', () => {
  assert.equal(photoDownloadExtension({ storageKey: 'photos/wall.jxl' }), 'jxl')
  assert.equal(
    photoDownloadExtension({ storageKey: 'photos/README' }, 'jpg'),
    'jpg',
  )
})

test('two rewrites within one second still get different addresses', () => {
  const first = photoDownloadUrl({
    storageKey: 'photos/wall.jpg',
    originalUrl: '',
    lastModified: '2026-12-06T10:00:00.000000001Z',
  })
  const second = photoDownloadUrl({
    storageKey: 'photos/wall.jpg',
    originalUrl: '',
    lastModified: '2026-12-06T10:00:00.000000002Z',
  })

  assert.notEqual(first, second)
})
