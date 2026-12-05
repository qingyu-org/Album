import type { Photo } from '~~/shared/types/domain'

/**
 * The address of a photo's original file, for a download.
 *
 * `originalUrl` is what the gallery can draw. On a JPEG XL upload that is a
 * derived JPEG, because browsers do not draw `.jxl`; the uploaded original
 * stays in storage under `storageKey`. Downloading through the API route serves
 * the stored file from any provider, so the original survives a format the
 * browser could not display.
 */
export function photoDownloadUrl(
  photo: Pick<Photo, 'storageKey' | 'originalUrl'> &
    Partial<Pick<Photo, 'lastModified' | 'fileSize'>>,
): string | undefined {
  const key =
    typeof photo.storageKey === 'string'
      ? photo.storageKey.trim().replace(/^\/+/, '')
      : ''
  if (key) {
    const url = '/image/' + key.split('/').map(encodeURIComponent).join('/')
    // The stored original is rewritten in place when its metadata changes (a
    // location erase, for one). The revision is the photo row's own timestamp,
    // so a browser or CDN that cached the previous bytes asks for a new address
    // instead of handing them out again. It names a version, not a permission.
    const revision =
      photo.lastModified ||
      (photo.fileSize != null ? String(photo.fileSize) : '')
    return revision ? `${url}?v=${encodeURIComponent(revision)}` : url
  }
  return typeof photo.originalUrl === 'string' && photo.originalUrl
    ? photo.originalUrl
    : undefined
}

/**
 * The extension of the stored original, for the name the browser saves it
 * under. A key without one answers the fallback.
 */
export function photoDownloadExtension(
  photo: Pick<Photo, 'storageKey'>,
  fallback = '',
): string {
  const key = typeof photo.storageKey === 'string' ? photo.storageKey : ''
  const name = key.split('/').pop() || ''
  const dot = name.lastIndexOf('.')
  return dot >= 0 && dot < name.length - 1
    ? name.slice(dot + 1).toLowerCase()
    : fallback
}
