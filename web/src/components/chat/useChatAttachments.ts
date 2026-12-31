import { useCallback, useEffect, useRef, useState } from 'react'
import type { DragEvent } from 'react'

import type { AttachmentPayload } from '../../api/studioChat'

// Shared by Studio chat and the desktop app's platform chats: the files a
// user attaches to the next message (the composer's paperclip, drag and drop,
// pasted screenshots).

export const MAX_ATTACHMENTS = 10
export const MAX_FILE_SIZE = 10 * 1024 * 1024 // 10 MB
export const ACCEPTED_MIME_TYPES = [
  'text/plain', 'text/html', 'text/css', 'text/csv', 'text/xml', 'text/markdown',
  'application/json', 'application/xml', 'application/yaml', 'application/pdf',
  'application/x-yaml',
  'image/png', 'image/jpeg', 'image/gif', 'image/webp',
]
export const ACCEPTED_EXTENSIONS = '.txt,.html,.htm,.css,.csv,.xml,.md,.json,.yaml,.yml,.log,.pdf,.png,.jpg,.jpeg,.gif,.webp'

export interface PendingAttachment {
  id: string
  file: File
  preview: string | null // object URL for image previews
  mimeType: string
  name: string
}

export interface ChatAttachments {
  attachments: PendingAttachment[]
  isDragOver: boolean
  /** Validates and adds files; problems go to onError as one message. */
  addFiles: (files: FileList | File[]) => void
  remove: (id: string) => void
  clear: () => void
  /** Puts back attachments taken for a send that failed. */
  restore: (list: PendingAttachment[]) => void
  /** The attachments as API payloads (base64). */
  toPayloads: () => Promise<AttachmentPayload[]>
  dragProps: {
    onDragOver: (e: DragEvent) => void
    onDragLeave: (e: DragEvent) => void
    onDrop: (e: DragEvent) => void
  }
}

async function toBase64(file: File): Promise<string> {
  const bytes = new Uint8Array(await file.arrayBuffer())
  let binary = ''
  for (let i = 0; i < bytes.byteLength; i++) binary += String.fromCharCode(bytes[i])
  return btoa(binary)
}

export default function useChatAttachments(onError: (message: string) => void): ChatAttachments {
  const [attachments, setAttachments] = useState<PendingAttachment[]>([])
  const [isDragOver, setIsDragOver] = useState(false)
  const onErrorRef = useRef(onError)
  useEffect(() => { onErrorRef.current = onError })

  const addFiles = useCallback((files: FileList | File[]) => {
    const fileArray = Array.from(files)
    const errors: string[] = []
    const prev = attachments
    const remaining = MAX_ATTACHMENTS - prev.length
    const toAdd: PendingAttachment[] = []
    for (const file of fileArray.slice(0, Math.max(0, remaining))) {
      if (file.size > MAX_FILE_SIZE || file.size === 0) {
        errors.push(`${file.name}: files must be non-empty and at most 10 MB`)
        continue
      }
      const isAcceptedMime = ACCEPTED_MIME_TYPES.some(t => file.type.startsWith(t.replace('*', '')))
      const ext = '.' + file.name.split('.').pop()?.toLowerCase()
      if (!isAcceptedMime && !ACCEPTED_EXTENSIONS.split(',').includes(ext)) {
        errors.push(`${file.name}: unsupported file type`)
        continue
      }
      toAdd.push({ id: crypto.randomUUID(), file, preview: file.type.startsWith('image/') ? URL.createObjectURL(file) : null, mimeType: file.type || 'application/octet-stream', name: file.name })
    }
    if (fileArray.length > remaining) errors.push(`Maximum ${MAX_ATTACHMENTS} files allowed; some files were not attached`)
    setAttachments([...prev, ...toAdd])
    if (errors.length > 0) onErrorRef.current(errors.join('; '))
  }, [attachments])

  const remove = useCallback((id: string) => {
    setAttachments(prev => {
      const removed = prev.find(a => a.id === id)
      if (removed?.preview) URL.revokeObjectURL(removed.preview)
      return prev.filter(a => a.id !== id)
    })
  }, [])

  const clear = useCallback(() => {
    setAttachments(prev => {
      prev.forEach(a => { if (a.preview) URL.revokeObjectURL(a.preview) })
      return []
    })
  }, [])

  const restore = useCallback((list: PendingAttachment[]) => {
    setAttachments(list.map(a => (a.file.type.startsWith('image/') ? { ...a, preview: URL.createObjectURL(a.file) } : a)))
  }, [])

  const toPayloads = useCallback(async (): Promise<AttachmentPayload[]> => {
    const payloads: AttachmentPayload[] = []
    for (const att of attachments) {
      payloads.push({ filename: att.name, mimeType: att.mimeType, data: await toBase64(att.file) })
    }
    return payloads
  }, [attachments])

  const onDragOver = useCallback((e: DragEvent) => { e.preventDefault(); e.stopPropagation(); setIsDragOver(true) }, [])
  const onDragLeave = useCallback((e: DragEvent) => { e.preventDefault(); e.stopPropagation(); setIsDragOver(false) }, [])
  const onDrop = useCallback((e: DragEvent) => {
    e.preventDefault()
    e.stopPropagation()
    setIsDragOver(false)
    if (e.dataTransfer.files && e.dataTransfer.files.length > 0) addFiles(e.dataTransfer.files)
  }, [addFiles])

  return { attachments, isDragOver, addFiles, remove, clear, restore, toPayloads, dragProps: { onDragOver, onDragLeave, onDrop } }
}
