import FilePanel from '@/components/chat/FilePanel'
import { useEffect, useMemo, useRef, useState } from 'react'
import { botFileAccess, BotFileTargetKind, invalidatesBotFiles, type BotArtifact, type BotArtifactReviewState } from '@/api/botFiles'
import type { BotScope } from '@/api/bots'
import type { FileAccessAdapter } from '@/components/chat/chatTypes'
import { getActiveTeam } from '@/api/teamContext'

/** Both surfaces resolve the same immutable ID; HTML/SVG never receive active media URLs. */
export default function BotArtifactView({ artifact, botId, scope, reviewState = 'pending', reviewSummary, onInvalidated, fileAccess, compact = false }: { artifact: BotArtifact; botId: string; scope: BotScope; reviewState?: BotArtifactReviewState; reviewSummary?: string; onInvalidated?: () => void; fileAccess?: FileAccessAdapter; compact?: boolean }) {
  const [open, setOpen] = useState(false)
  const team = getActiveTeam()
  const raster = artifact.media_type === 'image/png' || artifact.media_type === 'image/jpeg'
  const text = artifact.media_type.startsWith('text/') || ['application/json', 'application/xml', 'image/svg+xml'].includes(artifact.media_type)
  const access = useMemo(() => fileAccess || botFileAccess({ kind: BotFileTargetKind.Registry, botId, scope, path: artifact.relative_path, artifactId: artifact.id }, text ? 'text' : 'download', artifact.sha256), [fileAccess, botId, scope, artifact.id, artifact.relative_path, artifact.sha256, text, team])
  const [preview, setPreview] = useState<{ identity: string; url?: string; content?: string; error?: string; unavailable?: boolean }>()
  const downloadController = useRef<AbortController | null>(null)
  const previewController = useRef<AbortController | null>(null)
  useEffect(() => { setBusy(false); return () => downloadController.current?.abort() }, [access.identity])
  const [busy, setBusy] = useState(false)
  const [downloadError, setDownloadError] = useState('')
  useEffect(() => {
    const controller = new AbortController(); previewController.current = controller
    let objectURL: string | undefined
    setPreview(undefined); setDownloadError(''); setOpen(false)
    const load = async () => {
      try {
        if (raster) {
          const blob = await access.readBlob!(controller.signal)
          if (controller.signal.aborted) return
          objectURL = URL.createObjectURL(blob)
          setPreview({ identity: access.identity, url: objectURL })
        } else if (text) {
          const result = await access.readPreview(controller.signal)
          if (!controller.signal.aborted) setPreview({ identity: access.identity, content: result.content + (result.truncated ? '\n…Preview truncated' : '') })
        }
      } catch (error) {
        if (!controller.signal.aborted) {
          setPreview({ identity: access.identity, error: error instanceof Error ? error.message : 'Preview unavailable', unavailable: invalidatesBotFiles(error) })
          if (invalidatesBotFiles(error)) onInvalidated?.()
        }
      }
    }
    if (raster || text) void load()
    return () => { controller.abort(); if (objectURL) URL.revokeObjectURL(objectURL) }
  }, [access, raster, text, onInvalidated])
  const current = preview?.identity === access.identity ? preview : undefined
  const downloadControls = <>
    {(!compact || !current?.unavailable) && <button type="button" disabled={busy || current?.unavailable} className="mt-2 rounded px-3 py-2 text-sm hover:bg-background focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50" onClick={async () => {
      setBusy(true); setDownloadError('')
      downloadController.current?.abort()
      const request = new AbortController(); downloadController.current = request
      try { await access.download(request.signal) } catch (error) {
        if (request.signal.aborted) return
        setDownloadError(error instanceof Error ? error.message : 'Download unavailable')
        if (invalidatesBotFiles(error)) { previewController.current?.abort(); setPreview({ identity: access.identity, error: 'Files unavailable', unavailable: true }); setOpen(false); onInvalidated?.() }
      } finally { if (!request.signal.aborted) setBusy(false) }
    }}>{busy ? 'Preparing download…' : 'Download'}</button>}
    {downloadError && <p role="alert" className="text-sm">{downloadError}</p>}
  </>
  if (compact && raster) return <section data-artifact-id={artifact.id} data-artifact-sha256={artifact.sha256} aria-label={`File ready ${artifact.title || 'Screenshot'}`} className="min-w-0">
    {current?.error ? <p role="alert" className="text-sm text-destructive">{current.error}</p> : current?.url ? <button type="button" aria-label={`Open image ${artifact.title || 'Screenshot'}`} onClick={() => setOpen(true)} className="block max-w-full overflow-hidden rounded-lg focus-visible:ring-2 focus-visible:ring-ring" style={{ border: 0, background: 'transparent', padding: 0, width: 'fit-content' }}>
      <img src={current.url} alt={artifact.title || 'Screenshot'} className="block h-auto max-h-48 w-auto object-contain" style={{ width: 'auto', height: 'auto', maxWidth: '240px', maxHeight: '192px' }} />
    </button> : <p role="status" className="text-sm text-muted-foreground">Loading preview…</p>}
    {downloadControls}
    {open && current?.url && <FilePanel overlayOnly artifacts={[{ path: artifact.relative_path, fileName: artifact.relative_path.split('/').pop() || 'Screenshot', fileType: 'Image', toolName: 'write_file' }]} initialPath={artifact.relative_path} fileAccess={access} previewUrl={current.url} onClose={() => setOpen(false)} />}
  </section>
  return <section data-artifact-id={artifact.id} data-artifact-sha256={artifact.sha256} aria-label={`File ready ${artifact.title || artifact.relative_path}`} className="my-3 min-w-0 rounded-lg border border-border bg-card p-3 text-foreground">
    <p className="text-sm font-medium">{artifact.title || artifact.relative_path.split('/').pop()}</p>
    <p className="break-all text-xs text-muted-foreground">{artifact.relative_path} · {artifact.size_bytes || 0} bytes</p>
    <p className="my-2 text-xs text-muted-foreground">File available · Review {reviewState}{reviewSummary ? ` — ${reviewSummary}` : ''}</p>
    {current?.error ? <p role="alert" className="text-sm">{current.error}</p> : current?.url ? <img src={current.url} alt={artifact.title || 'Generated image'} className="max-h-96 w-full rounded object-contain" /> : current?.content !== undefined ? <pre className="max-h-96 overflow-auto whitespace-pre-wrap break-words text-xs">{current.content}</pre> : raster || text ? <p role="status" className="text-sm">Loading preview…</p> : <p className="text-xs text-muted-foreground">Download to view this file.</p>}
    {downloadControls}
  </section>
}
