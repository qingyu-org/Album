import assert from 'node:assert/strict'
import test from 'node:test'

import {
  createScrollLock,
  scrollLockPadding,
  useViewerScrollLock,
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

// The composable reads the page at each opening. A gallery can grow, the
// window can be resized and the scrollbar can come or go between two openings,
// so a snapshot from the first one must not be reused for the second.
const installDom = ({
  viewportWidth,
  documentWidth,
  paddingRight,
  supportsGutter = false,
}) => {
  const body = {
    style: { overflow: '', paddingRight },
    computedPaddingRight: Number.parseFloat(paddingRight) || 0,
  }
  globalThis.document = {
    body,
    documentElement: { clientWidth: documentWidth },
  }
  globalThis.window = { innerWidth: viewportWidth }
  globalThis.getComputedStyle = () => ({ paddingRight })
  globalThis.CSS = { supports: () => supportsGutter }
  return body
}

const removeDom = () => {
  delete globalThis.document
  delete globalThis.window
  delete globalThis.getComputedStyle
  delete globalThis.CSS
}

test('reopening the viewer reads the layout again instead of the first snapshot', () => {
  const body = installDom({
    viewportWidth: 1200,
    documentWidth: 1185,
    paddingRight: '6px',
  })
  const lock = useViewerScrollLock()

  lock.acquire()
  assert.equal(body.style.overflow, 'hidden')
  assert.equal(body.style.paddingRight, '21px')
  // A second acquire while the lock is held must not pad twice.
  lock.acquire()
  assert.equal(body.style.paddingRight, '21px')

  lock.release()
  assert.equal(body.style.overflow, '')
  assert.equal(body.style.paddingRight, '6px')

  // The scrollbar is gone by the second opening.
  globalThis.document.documentElement.clientWidth = 1200
  globalThis.window.innerWidth = 1200
  lock.acquire()
  assert.equal(body.style.paddingRight, '6px')
  lock.release()
  assert.equal(body.style.paddingRight, '6px')

  removeDom()
})

test('a gutter browser is not padded on the first or a later opening', () => {
  const body = installDom({
    viewportWidth: 1200,
    documentWidth: 1185,
    paddingRight: '6px',
    supportsGutter: true,
  })
  const lock = useViewerScrollLock()

  lock.acquire()
  assert.equal(body.style.paddingRight, '6px')
  lock.release()
  lock.acquire()
  assert.equal(body.style.paddingRight, '6px')
  lock.release()

  removeDom()
})
