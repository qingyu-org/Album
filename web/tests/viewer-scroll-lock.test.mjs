import assert from 'node:assert/strict'
import test from 'node:test'

import {
  createScrollLock,
  scrollLockPadding,
} from '../app/composables/useViewerScrollLock.ts'

const environment = (overrides = {}) => {
  const body = {
    style: { overflow: '', paddingRight: '' },
    computedPaddingRight: 0,
  }
  return {
    body,
    viewportWidth: 1200,
    documentWidth: 1200,
    supportsScrollbarGutter: false,
    ...overrides,
    ...(overrides.body ? { body: overrides.body } : { body }),
  }
}

test('a stable scrollbar gutter needs no padding', () => {
  assert.equal(
    scrollLockPadding(
      environment({
        supportsScrollbarGutter: true,
        documentWidth: 1185,
      }),
    ),
    0,
  )
})

test('an overlay scrollbar never takes width away', () => {
  assert.equal(scrollLockPadding(environment()), 0)
})

test('a classic scrollbar is padded by the width it occupied', () => {
  assert.equal(scrollLockPadding(environment({ documentWidth: 1185 })), 15)
})

test('the lock adds the lost width to the existing inline padding', () => {
  const body = {
    style: { overflow: 'scroll', paddingRight: '6px' },
    computedPaddingRight: 6,
  }
  const lock = createScrollLock(environment({ body, documentWidth: 1185 }))

  lock.acquire()

  assert.equal(body.style.overflow, 'hidden')
  assert.equal(body.style.paddingRight, '21px')
  assert.equal(lock.isLocked(), true)
})

test('release restores exactly the inline styles the lock replaced', () => {
  const body = {
    style: { overflow: 'scroll', paddingRight: '6px' },
    computedPaddingRight: 6,
  }
  const lock = createScrollLock(environment({ body, documentWidth: 1185 }))

  lock.acquire()
  lock.acquire()
  lock.release()

  assert.equal(body.style.overflow, 'scroll')
  assert.equal(body.style.paddingRight, '6px')
  assert.equal(lock.isLocked(), false)

  // A second release has nothing left to put back and must not invent a value.
  lock.release()
  assert.equal(body.style.overflow, 'scroll')
})

test('a page whose width is already reserved is not padded', () => {
  const body = {
    style: { overflow: '', paddingRight: '' },
    computedPaddingRight: 0,
  }
  createScrollLock(environment({ body })).acquire()

  assert.equal(body.style.overflow, 'hidden')
  assert.equal(body.style.paddingRight, '')
})
