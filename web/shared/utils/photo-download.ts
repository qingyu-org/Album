import type { Photo } from '~~/shared/types/domain'

type DownloadPhoto = Pick<
  Photo,
  | 'id'
  | 'title'
  | 'originalUrl'
  | 'storageKey'
  | 'lastModified'
  | 'fileSize'
  | 'isLivePhoto'
  | 'livePhotoVideoUrl'
  | 'livePhotoVideoKey'
>

const imageTypes = new Map([
  ['image/jpeg', 'jpg'],
  ['image/png', 'png'],
  ['image/webp', 'webp'],
  ['image/gif', 'gif'],
  ['image/avif', 'avif'],
  ['image/heic', 'heic'],
  ['image/heif', 'heif'],
  ['image/jxl', 'jxl'],
  ['image/bmp', 'bmp'],
  ['image/tiff', 'tiff'],
])
const videoTypes = new Map([
  ['video/quicktime', 'mov'],
  ['video/mp4', 'mp4'],
  ['video/webm', 'webm'],
])
const imagePattern = /\.(jpe?g|png|webp|gif|avif|heic|heif|jxl|bmp|tiff?)$/i
const videoPattern = /\.(mov|mp4|webm|m4v)$/i

function extensionFrom(source: string | null | undefined, pattern: RegExp) {
  return source?.split(/[?#]/, 1)[0]?.match(pattern)?.[1]?.toLowerCase()
}

function resolveExtension(
  mime: string,
  types: Map<string, string>,
  pattern: RegExp,
  sources: Array<string | null | undefined>,
  fallback: string,
) {
  const normalized = mime.split(';')[0]?.trim().toLowerCase() ?? ''
  const fromMime = types.get(normalized)
  if (fromMime) return fromMime
  for (const source of sources) {
    const found = extensionFrom(source, pattern)
    if (found) return found
  }
  return fallback
}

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

/**
 * The address of a Live Photo's companion video, preferring the same-origin
 * media route so a provider without CORS headers still downloads.
 */
export function photoLiveVideoDownloadUrl(
  photo: Pick<Photo, 'livePhotoVideoKey' | 'livePhotoVideoUrl'>,
): string | undefined {
  const key =
    typeof photo.livePhotoVideoKey === 'string'
      ? photo.livePhotoVideoKey.trim().replaceAll('\\', '/').replace(/^\/+/, '')
      : ''
  if (key) {
    return (
      '/image/' +
      key.split('/').filter(Boolean).map(encodeURIComponent).join('/')
    )
  }
  const url =
    typeof photo.livePhotoVideoUrl === 'string'
      ? photo.livePhotoVideoUrl.trim()
      : ''
  return url || undefined
}

/**
 * The files one photo contributes to a download: its stored original and, for
 * a Live Photo with a matched companion, the video beside it. The response
 * type names the saved extension first because a protected route can serve
 * different bytes than the URL suffix suggests; metadata and the address are
 * fallbacks for generic responses.
 */
export function photoDownloadFiles(photo: DownloadPhoto) {
  const source = photoDownloadUrl(photo)
  if (!source) return []

  const name = photo.title || `photo-${photo.id}`
  const files = [
    {
      url: source,
      filename(mime: string) {
        const suffix = resolveExtension(
          mime,
          imageTypes,
          imagePattern,
          [source, photo.storageKey],
          'jpg',
        )
        return `${name}.${suffix}`
      },
    },
  ]
  const video = photoLiveVideoDownloadUrl(photo)
  if (photo.isLivePhoto && video) {
    files.push({
      url: video,
      filename(mime: string) {
        const suffix = resolveExtension(
          mime,
          videoTypes,
          videoPattern,
          [video, photo.livePhotoVideoKey],
          'mov',
        )
        return `${name}.${suffix}`
      },
    })
  }
  return files
}

/** The saved name of a single downloaded original. */
export function photoDownloadFilename(photo: DownloadPhoto, mime: string) {
  return photoDownloadFiles(photo)[0]?.filename(mime)
}

/**
 * Assigns every photo a unique, filesystem-safe stem and expands each into its
 * download files. Counters are remembered per stem, and the stem leaves room
 * for the longest extension and a ten-digit counter within 255 UTF-8 bytes, so
 * duplicate Live Photo pairs stay together and no archive entry is truncated.
 */
export function planPhotoDownloads(photos: DownloadPhoto[]) {
  const nextIndex = new Map<string, number>()
  const buffer = new Uint8Array(255 - ' (4294967295).heic'.length)
  const encoder = new TextEncoder()
  return photos.flatMap((photo) => {
    const sanitized =
      (photo.title || `photo-${photo.id}`)
        .normalize()
        .replace(/[\\/:*?"<>|]|\p{Cc}/gu, '_')
        .trim()
        .replace(/[. ]+$/, '') || 'photo'
    const { read } = encoder.encodeInto(sanitized, buffer)
    const base = sanitized.slice(0, read)
    const key = base.toLowerCase()
    let title = base
    let index = nextIndex.get(key)
    if (index !== undefined) {
      do {
        title = `${base} (${index++})`
      } while (nextIndex.has(title.toLowerCase()))
      nextIndex.set(key, index)
    }
    nextIndex.set(title.toLowerCase(), 2)
    return photoDownloadFiles({ ...photo, title })
  })
}

type DownloadFile = ReturnType<typeof photoDownloadFiles>[number]

async function fetchDownloadFile(file: DownloadFile) {
  const response = await fetch(file.url)
  if (!response.ok || !response.body) throw new Error(`HTTP ${response.status}`)
  // Finish reading this file before writing its ZIP header so a broken
  // network stream can be skipped without corrupting the rest of the archive.
  const input = await response.blob()
  if (!input.size) throw new Error('Empty download')
  return {
    name: file.filename(
      input.type || response.headers.get('content-type') || '',
    ),
    input,
  }
}

function saveBlob(blob: Blob, name: string) {
  const link = document.createElement('a')
  const url = URL.createObjectURL(blob)
  link.href = url
  link.download = name
  document.body.appendChild(link)
  link.click()
  link.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export async function downloadPhotoFiles(
  files: DownloadFile[],
  progress: (count: number) => void,
) {
  if (!files.length) return 0
  if (files.length === 1) {
    const file = await fetchDownloadFile(files[0]!)
    saveBlob(file.input, file.name)
    return 1
  }

  const filename = `Memora-${new Date().toISOString().slice(0, 10)}.zip`
  const browser = window as Window & {
    showSaveFilePicker?: (options: {
      suggestedName: string
    }) => Promise<FileSystemFileHandle>
  }
  const handle = await browser.showSaveFilePicker?.({ suggestedName: filename })
  const { makeZip } = await import('client-zip')
  let completed = 0
  async function* entries() {
    for (const [index, file] of files.entries()) {
      progress(index + 1)
      let entry
      try {
        entry = await fetchDownloadFile(file)
      } catch (error) {
        console.error('Failed to fetch photo or video:', error)
        continue
      }
      yield entry
      completed++
    }
    if (!completed) throw new Error('No downloadable files')
  }
  if (handle) {
    const writable = await handle.createWritable()
    await makeZip(entries()).pipeTo(writable)
  } else {
    const archive = await new Response(makeZip(entries())).blob()
    saveBlob(archive, filename)
  }
  return completed
}
