/**
 * The selection behind the dashboard photo list.
 *
 * The table and the masonry view show the same page of photos and write into
 * the same selection, keyed by photo id rather than by row position. A range
 * or a batch action therefore follows what is on screen right now: a photo
 * that the current filter or page no longer shows is not acted on, and
 * switching views keeps every selected photo that is still visible.
 */
export type PhotoSelection = Record<string, boolean>

export interface SelectablePhoto {
  id: string
}

/** The photos of the given order that the selection holds. */
export function selectedVisiblePhotos<T extends SelectablePhoto>(
  photos: readonly T[],
  selection: PhotoSelection,
): T[] {
  return photos.filter((photo) => selection[photo.id] === true)
}

/**
 * The selection after a click on one photo, or after a Shift-click across
 * `rangeIds`. Only ids in `visibleIds` are written: a range computed over the
 * visible order must not reach a row the user cannot see.
 */
export function updatePhotoSelection(
  selection: PhotoSelection,
  visibleIds: readonly string[],
  rangeIds: readonly string[],
  value: boolean,
): PhotoSelection {
  const visible = new Set(visibleIds)
  const next: PhotoSelection = { ...selection }
  for (const id of rangeIds) {
    if (!visible.has(id)) continue
    if (value) next[id] = true
    else delete next[id]
  }
  return next
}

/** How many of the visible photos are selected. */
export function countVisibleSelection(
  photos: readonly SelectablePhoto[],
  selection: PhotoSelection,
): number {
  let count = 0
  for (const photo of photos) {
    if (selection[photo.id] === true) count += 1
  }
  return count
}
