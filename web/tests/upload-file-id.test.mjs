import assert from 'node:assert/strict'
import test from 'node:test'

import { createUploadFileId } from '../shared/utils/upload-file-id.ts'

const UUID_V4 =
  /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/

test('a secure context uses crypto.randomUUID as it is', () => {
  let fallbackCalls = 0
  const id = createUploadFileId({
    randomUUID: () => 'a4f0c94e-1c6d-4f7c-9a1b-2f34a5b6c7d8',
    getRandomValues: () => {
      fallbackCalls += 1
      throw new Error('the fallback must not run')
    },
  })

  assert.equal(id, 'a4f0c94e-1c6d-4f7c-9a1b-2f34a5b6c7d8')
  assert.equal(fallbackCalls, 0)
})

test('a plain-HTTP page without randomUUID still gets a version 4 UUID', () => {
  const bytes = new Uint8Array(16)
  for (let index = 0; index < bytes.length; index += 1) bytes[index] = index
  let filled = 0

  const id = createUploadFileId({
    getRandomValues: (target) => {
      filled += 1
      target.set(bytes)
      return target
    },
  })

  assert.equal(filled, 1)
  assert.match(id, UUID_V4)
  // The two fixed nibbles are the version and the RFC 4122 variant, not the
  // random bytes the source handed over.
  assert.equal(id.split('-')[2][0], '4')
  assert.ok(['8', '9', 'a', 'b'].includes(id.split('-')[3][0]))
})

test('two files uploaded in the same millisecond keep distinct ids', () => {
  const first = createUploadFileId(globalThis.crypto)
  const second = createUploadFileId(globalThis.crypto)

  assert.match(first, UUID_V4)
  assert.match(second, UUID_V4)
  assert.notEqual(first, second)
})
