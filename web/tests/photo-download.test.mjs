import assert from 'node:assert/strict'
import test from 'node:test'

import {
  downloadPhotoFiles,
  photoDownloadExtension,
  photoDownloadFilename,
  photoDownloadFiles,
  photoDownloadUrl,
  planPhotoDownloads,
} from '../shared/utils/photo-download.ts'

const photo = {
  id: 'IMG_9738',
  title: 'IMG 9738',
  storageKey: '',
  originalUrl: '/image/IMG_9738',
  isLivePhoto: 0,
  livePhotoVideoUrl: null,
  livePhotoVideoKey: null,
}

function photoDownloadName(item, mime) {
  return photoDownloadFiles(item)[0]?.filename(mime)
}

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

test('a Live Photo contributes its original and companion video under one name', () => {
  const live = {
    ...photo,
    title: '旅行/日落',
    originalUrl: '/storage/IMG_9738.jpeg',
    storageKey: 'IMG_9738.HEIC',
    isLivePhoto: 1,
    livePhotoVideoUrl: '/image/__photo__/IMG_9738/live',
    livePhotoVideoKey: 'IMG_9738.MOV',
  }
  const files = planPhotoDownloads([live, { ...live, id: 'duplicate' }])
  assert.equal(files[0]?.url, '/image/IMG_9738.HEIC')
  assert.deepEqual(
    files.map((file) => file.filename('application/octet-stream')),
    [
      '旅行_日落.heic',
      '旅行_日落.mov',
      '旅行_日落 (2).heic',
      '旅行_日落 (2).mov',
    ],
  )
})

test('archive names reserve room for duplicate counters and extensions in UTF-8', () => {
  const longTitle = '旅行📸'.repeat(45)
  const files = planPhotoDownloads([
    { ...photo, title: longTitle + 'A' },
    { ...photo, title: longTitle + 'B' },
    { ...photo, title: 'a'.repeat(300) },
  ])
  const names = files.map((file) => file.filename('image/heic'))
  assert.equal(new Set(names).size, 3)
  assert.match(names[1], / \(2\)\.heic$/)
  for (const name of names) {
    assert.ok(Buffer.byteLength(name) <= 255)
    assert.equal(Buffer.from(name).toString(), name)
  }
})

test('shared long prefixes use consecutive counters and skip existing names', () => {
  const prefix = 'a'.repeat(250)
  const photos = Array.from({ length: 1000 }, (_, index) => ({
    ...photo,
    title: prefix + index,
  }))
  const names = planPhotoDownloads(photos).map((file) =>
    file.filename('image/jpeg'),
  )
  assert.equal(new Set(names).size, 1000)
  assert.match(names[999], / \(1000\)\.jpg$/)
  const existing = planPhotoDownloads(
    ['Lake', 'Lake (2)', 'lake'].map((title) => ({ ...photo, title })),
  )
  assert.equal(existing[2]?.filename('image/jpeg'), 'lake (3).jpg')
})

test('an interrupted response skips only that file in the ZIP', async (t) => {
  const chunks = []
  const writable = new WritableStream({
    write(chunk) {
      chunks.push(Buffer.from(chunk))
    },
  })
  Object.defineProperty(globalThis, 'window', {
    configurable: true,
    value: {
      showSaveFilePicker: async () => ({
        createWritable: async () => writable,
      }),
    },
  })
  t.after(() => {
    Reflect.deleteProperty(globalThis, 'window')
  })
  t.mock.method(console, 'error', () => {})
  t.mock.method(globalThis, 'fetch', async (url) => {
    if (url === '/broken') {
      return new Response(
        new ReadableStream({
          pull(controller) {
            controller.error(new Error('Connection interrupted'))
          },
        }),
      )
    }
    return new Response(`source:${url}`, {
      headers: { 'content-type': 'image/heic' },
    })
  })
  const files = planPhotoDownloads(
    ['first', 'broken', 'last'].map((title) => ({
      ...photo,
      title,
      originalUrl: `/${title}`,
    })),
  )
  assert.equal(await downloadPhotoFiles(files, () => {}), 2)
  const archive = Buffer.concat(chunks)
  assert.ok(archive.includes('first.heic'))
  assert.ok(archive.includes('source:/first'))
  assert.ok(archive.includes('last.heic'))
  assert.ok(archive.includes('source:/last'))
  assert.ok(!archive.includes('broken.heic'))
})

test('protected photo downloads use the response image type', () => {
  assert.equal(photoDownloadName(photo, 'image/jpeg'), 'IMG 9738.jpg')
  assert.equal(
    photoDownloadName({ ...photo, storageKey: 'a.heic' }, 'image/jpeg'),
    'IMG 9738.jpg',
  )
  assert.equal(
    photoDownloadName({ ...photo, storageKey: 'a.jxl' }, 'image/jxl'),
    'IMG 9738.jxl',
  )
  assert.equal(
    photoDownloadFilename(
      { ...photo, storageKey: 'a.jpg' },
      'image/png; charset=binary',
    ),
    'IMG 9738.png',
  )
})

test('generic responses use only image suffixes from filenames or URL paths', () => {
  assert.equal(
    photoDownloadName(
      { ...photo, storageKey: 'album/a.PNG' },
      'application/octet-stream',
    ),
    'IMG 9738.png',
  )
  assert.equal(
    photoDownloadName(
      { ...photo, originalUrl: 'https://cdn.example/a.webp?sig=x.y#z' },
      '',
    ),
    'IMG 9738.webp',
  )
  assert.equal(
    photoDownloadName(
      {
        ...photo,
        title: null,
        originalUrl: 'https://cdn.example/original?x=.exe',
      },
      '',
    ),
    'photo-IMG_9738.jpg',
  )
})

test('only matched live photos add a same-name video after the original', () => {
  const live = {
    ...photo,
    isLivePhoto: 1,
    livePhotoVideoUrl: '/image/__photo__/IMG_9738/live',
    livePhotoVideoKey: 'album/a.MP4',
  }
  const files = photoDownloadFiles(live)
  assert.deepEqual(
    files.map((file) => file.url),
    [photo.originalUrl, '/image/album/a.MP4'],
  )
  assert.equal(files[0]?.filename('image/heic'), 'IMG 9738.heic')
  assert.equal(files[1]?.filename('video/quicktime'), 'IMG 9738.mov')
  assert.equal(files[1]?.filename('video/mp4'), 'IMG 9738.mp4')
  assert.equal(files[1]?.filename('application/octet-stream'), 'IMG 9738.mp4')
  assert.equal(photoDownloadFiles({ ...live, isLivePhoto: 0 }).length, 1)
  assert.equal(
    photoDownloadFiles({
      ...live,
      livePhotoVideoUrl: null,
      livePhotoVideoKey: null,
    }).length,
    1,
  )
  assert.equal(
    photoDownloadFiles({ ...live, livePhotoVideoKey: null })[1]?.url,
    live.livePhotoVideoUrl,
  )
})
