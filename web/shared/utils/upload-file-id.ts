/**
 * The client-side id of one file in the upload queue.
 *
 * It only has to be unique within the page: it keys the queue entry the user
 * sees and is never sent to the server as a photo id, storage key or task id.
 * `crypto.randomUUID` is exactly that, but it is only exposed in a secure
 * context — on a LAN address over plain HTTP it is `undefined`, and an upload
 * page opened there must keep working. `crypto.getRandomValues` is available in
 * both contexts, so the fallback builds a version 4 UUID from sixteen random
 * bytes: the same shape, the same uniqueness, no dependency on HTTPS.
 */
export interface FileIdCrypto {
  randomUUID?: () => string
  getRandomValues: <T extends ArrayBufferView | null>(array: T) => T
}

const hex = Array.from({ length: 256 }, (_, index) =>
  index.toString(16).padStart(2, '0'),
)

export function createUploadFileId(
  source: FileIdCrypto = globalThis.crypto as unknown as FileIdCrypto,
): string {
  if (typeof source?.randomUUID === 'function') {
    return source.randomUUID()
  }
  if (typeof source?.getRandomValues !== 'function') {
    throw new Error('This browser cannot generate an upload id')
  }
  const bytes = new Uint8Array(16)
  source.getRandomValues(bytes)
  // RFC 4122 version 4: the version nibble is 0100 and the variant is 10xx.
  bytes[6] = (bytes[6]! & 0x0f) | 0x40
  bytes[8] = (bytes[8]! & 0x3f) | 0x80
  const parts = [
    hex[bytes[0]!]! + hex[bytes[1]!]! + hex[bytes[2]!]! + hex[bytes[3]!]!,
    hex[bytes[4]!]! + hex[bytes[5]!]!,
    hex[bytes[6]!]! + hex[bytes[7]!]!,
    hex[bytes[8]!]! + hex[bytes[9]!]!,
    hex[bytes[10]!]! +
      hex[bytes[11]!]! +
      hex[bytes[12]!]! +
      hex[bytes[13]!]! +
      hex[bytes[14]!]! +
      hex[bytes[15]!]!,
  ]
  return parts.join('-')
}
