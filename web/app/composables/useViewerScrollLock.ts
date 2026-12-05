/**
 * The body scroll lock the photo viewer holds while it is open.
 *
 * Hiding the body's overflow takes the page's scrollbar away, and with it the
 * width that scrollbar occupied: the whole gallery shifts sideways by that
 * much and back again when the viewer closes. A stable scrollbar gutter already
 * reserves the space, so nothing moves and nothing needs compensating. Browsers
 * that draw an overlay scrollbar (phones, most trackpads) never took the width
 * away either — their `innerWidth` and `clientWidth` agree — so they are left
 * alone. Only a traditional scrollbar on a browser without a gutter needs the
 * body padded by the width it just lost.
 *
 * The lock remembers the inline styles it replaced and puts exactly those back,
 * on close and when the viewer's route is left.
 */
export interface ScrollLockTarget {
  style: { overflow: string; paddingRight: string }
  /** The body's computed right padding at the moment the lock is taken. */
  computedPaddingRight: number
}

export interface ScrollLockEnvironment {
  body: ScrollLockTarget
  /** Window width, including any scrollbar. */
  viewportWidth: number
  /** Document width, excluding the classic scrollbar. */
  documentWidth: number
  supportsScrollbarGutter: boolean
}

/**
 * How many pixels of right padding the lock has to add. Zero means the page's
 * width is already reserved and must not move.
 */
export function scrollLockPadding(environment: ScrollLockEnvironment): number {
  if (environment.supportsScrollbarGutter) return 0
  const scrollbarWidth = environment.viewportWidth - environment.documentWidth
  return scrollbarWidth > 0 ? scrollbarWidth : 0
}

export function createScrollLock(environment: ScrollLockEnvironment) {
  let saved: { overflow: string; paddingRight: string } | null = null

  const isLocked = () => saved !== null

  const acquire = () => {
    if (saved) return
    const { body } = environment
    saved = {
      overflow: body.style.overflow,
      paddingRight: body.style.paddingRight,
    }
    body.style.overflow = 'hidden'
    const extra = scrollLockPadding(environment)
    if (extra > 0) {
      body.style.paddingRight = `${body.computedPaddingRight + extra}px`
    }
  }

  const release = () => {
    if (!saved) return
    environment.body.style.overflow = saved.overflow
    environment.body.style.paddingRight = saved.paddingRight
    saved = null
  }

  return { acquire, release, isLocked }
}

const supportsScrollbarGutter = () => {
  if (typeof CSS === 'undefined' || typeof CSS.supports !== 'function') {
    return false
  }
  return CSS.supports('scrollbar-gutter', 'stable')
}

const readEnvironment = (): ScrollLockEnvironment => {
  const body = document.body
  return {
    body: {
      style: body.style,
      computedPaddingRight:
        Number.parseFloat(getComputedStyle(body).paddingRight) || 0,
    },
    viewportWidth: window.innerWidth,
    documentWidth: document.documentElement.clientWidth,
    supportsScrollbarGutter: supportsScrollbarGutter(),
  }
}

export function useViewerScrollLock() {
  let lock: ReturnType<typeof createScrollLock> | null = null

  const acquire = () => {
    if (typeof document === 'undefined') return
    // A lock that is still held means this is not a new opening; re-reading
    // now would see the padding the lock itself added and pad it twice.
    if (lock?.isLocked()) return
    // Read the page as it is at this opening. The gallery may have grown, the
    // window may have been resized and the scrollbar may have come or gone
    // since the last time the viewer was open, so the previous snapshot is
    // discarded rather than reused.
    lock = createScrollLock(readEnvironment())
    lock.acquire()
  }

  const release = () => {
    lock?.release()
    lock = null
  }

  return { acquire, release }
}
