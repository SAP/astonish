import { useCallback, useState } from 'react'

import { BOT_UPLOAD_MAX_BYTES, uploadBotFile, type BotUploadResult } from '@/api/bots'

/** Most files one message can carry. */
export const BOT_MAX_ATTACHMENTS = 20

export interface BotPendingFile {
  id: string
  file: File
}

export interface BotAttachments {
  files: BotPendingFile[]
  /** Set while the files of a send are being uploaded. */
  uploading: boolean
  /** "Uploading 2 of 3: data.zip" while uploading. */
  progress: string | null
  error: string | null
  add: (files: FileList | File[]) => void
  remove: (id: string) => void
  clearError: () => void
  /**
   * Uploads every pending file into the Bot's computer. Resolves with the
   * results and clears the list, or rejects (the list is kept) so the user
   * can retry or remove the failing file.
   */
  uploadAll: () => Promise<BotUploadResult[]>
}

let seq = 0

/** Pasted, dropped or picked files waiting to be sent to a Bot. */
export default function useBotAttachments(botId: string): BotAttachments {
  const [files, setFiles] = useState<BotPendingFile[]>([])
  const [uploading, setUploading] = useState(false)
  const [progress, setProgress] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)

  const add = useCallback((list: FileList | File[]) => {
    const incoming = Array.from(list)
    if (incoming.length === 0) return
    const problems: string[] = []
    const accepted: BotPendingFile[] = []
    let room = BOT_MAX_ATTACHMENTS - files.length
    for (const file of incoming) {
      if (file.size > BOT_UPLOAD_MAX_BYTES) {
        problems.push(`${file.name} is larger than ${BOT_UPLOAD_MAX_BYTES / (1024 * 1024)} MB`)
        continue
      }
      if (room <= 0) {
        problems.push(`At most ${BOT_MAX_ATTACHMENTS} files per message`)
        break
      }
      room--
      accepted.push({ id: `att-${++seq}`, file })
    }
    if (accepted.length > 0) setFiles(prev => [...prev, ...accepted])
    setError(problems.length > 0 ? problems.join('; ') : null)
  }, [files.length])

  const remove = useCallback((id: string) => setFiles(prev => prev.filter(f => f.id !== id)), [])
  const clearError = useCallback(() => setError(null), [])

  const uploadAll = useCallback(async () => {
    if (files.length === 0) return []
    setUploading(true)
    setError(null)
    const done: BotUploadResult[] = []
    const uploadedIds = new Set<string>()
    try {
      for (let i = 0; i < files.length; i++) {
        const pending = files[i]
        setProgress(files.length > 1 ? `Uploading ${i + 1} of ${files.length}: ${pending.file.name}` : `Uploading ${pending.file.name}`)
        try {
          done.push(await uploadBotFile(botId, pending.file))
          uploadedIds.add(pending.id)
        } catch (err) {
          const message = err instanceof Error ? err.message : String(err)
          throw new Error(`Could not upload ${pending.file.name}: ${message}`, { cause: err })
        }
      }
      setFiles([])
      return done
    } catch (err) {
      // Keep only the files that were not uploaded yet.
      setFiles(prev => prev.filter(f => !uploadedIds.has(f.id)))
      setError(err instanceof Error ? err.message : String(err))
      throw err
    } finally {
      setUploading(false)
      setProgress(null)
    }
  }, [botId, files])

  return { files, uploading, progress, error, add, remove, clearError, uploadAll }
}
