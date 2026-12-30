import type { AttachmentPayload } from '@/api/studioChat'

/** Largest image accepted from a paste (the model providers' common limit). */
export const MAX_PASTED_IMAGE_BYTES = 5 * 1024 * 1024
/** Most images one message can carry. */
export const MAX_PASTED_IMAGES = 8

const IMAGE_TYPES = new Set(['image/png', 'image/jpeg', 'image/gif', 'image/webp'])

const EXTENSION: Record<string, string> = { 'image/png': 'png', 'image/jpeg': 'jpg', 'image/gif': 'gif', 'image/webp': 'webp' }

/** Reads a file as base64 (no data-url prefix). */
function readBase64(file: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onerror = () => reject(reader.error ?? new Error('could not read the image'))
    reader.onload = () => {
      const url = String(reader.result ?? '')
      resolve(url.slice(url.indexOf(',') + 1))
    }
    reader.readAsDataURL(file)
  })
}

export interface PastedImages {
  images: AttachmentPayload[]
  /** Why some pasted items were not added (too large, too many, not an image type). */
  rejected: string[]
}

/**
 * Takes the images of a paste (screenshots, copied images) as attachments,
 * numbered after `start` like the TUI's [image #n] placeholders.
 */
export async function imagesFromClipboard(data: DataTransfer | null, start: number, room: number): Promise<PastedImages> {
  const out: PastedImages = { images: [], rejected: [] }
  if (!data) return out
  const files: File[] = []
  for (const item of Array.from(data.items ?? [])) {
    if (item.kind === 'file' && item.type.startsWith('image/')) {
      const f = item.getAsFile()
      if (f) files.push(f)
    }
  }
  if (files.length === 0) {
    for (const f of Array.from(data.files ?? [])) if (f.type.startsWith('image/')) files.push(f)
  }
  let n = start
  for (const f of files) {
    if (out.images.length >= room) {
      out.rejected.push(`At most ${MAX_PASTED_IMAGES} images per message.`)
      break
    }
    if (!IMAGE_TYPES.has(f.type)) {
      out.rejected.push(`${f.type} images are not supported (use PNG, JPEG, GIF or WebP).`)
      continue
    }
    if (f.size > MAX_PASTED_IMAGE_BYTES) {
      out.rejected.push(`An image is larger than ${MAX_PASTED_IMAGE_BYTES / 1024 / 1024} MB.`)
      continue
    }
    n++
    out.images.push({ filename: `image-${n}.${EXTENSION[f.type]}`, mimeType: f.type, data: await readBase64(f) })
  }
  return out
}
