import { useCallback, useEffect, useRef, useState } from 'react'
import { AlertCircle, CheckCircle2, Download, Loader2 } from 'lucide-react'
import { Channel, invoke } from '@tauri-apps/api/core'
import { listen } from '@tauri-apps/api/event'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { isTauri } from './localEngine'

/** Tauri event emitted by the app menu (Check for Updates…). */
export const CHECK_UPDATES_EVENT = 'app://check-updates'
/** Window event for in-app triggers (Settings → About). */
export const CHECK_UPDATES_WINDOW_EVENT = 'astonish:check-updates'

/** Result of the Rust `check_for_update` command. */
export interface UpdateInfo {
  status: 'not_configured' | 'up_to_date' | 'available'
  current: string
  version?: string
  notes?: string
}

export const UpdateState = {
  Closed: 'closed',
  Checking: 'checking',
  UpToDate: 'up_to_date',
  Available: 'available',
  Downloading: 'downloading',
  Error: 'error',
  NotConfigured: 'not_configured',
} as const
export type UpdateStateId = typeof UpdateState[keyof typeof UpdateState]

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(0)} KB`
  return `${(n / (1024 * 1024)).toFixed(1)} MB`
}

function errorText(err: unknown): string {
  if (err instanceof Error) return err.message
  return typeof err === 'string' ? err : 'Something went wrong.'
}

/** The update dialog. Renders nothing outside the desktop app. */
export default function UpdateDialog() {
  if (!isTauri()) return null
  return <UpdateDialogInner />
}

function UpdateDialogInner() {
  const [state, setState] = useState<UpdateStateId>(UpdateState.Closed)
  const [info, setInfo] = useState<UpdateInfo | null>(null)
  const [error, setError] = useState('')
  const [downloaded, setDownloaded] = useState(0)
  // The action Retry repeats.
  const lastAction = useRef<'check' | 'install'>('check')
  const runId = useRef(0)

  const check = useCallback(async () => {
    const id = ++runId.current
    lastAction.current = 'check'
    setError('')
    setState(UpdateState.Checking)
    try {
      const result = await invoke<UpdateInfo>('check_for_update')
      if (id !== runId.current) return
      setInfo(result)
      setState(
        result.status === 'available' ? UpdateState.Available
          : result.status === 'up_to_date' ? UpdateState.UpToDate
            : UpdateState.NotConfigured,
      )
    } catch (err) {
      if (id !== runId.current) return
      setError(errorText(err))
      setState(UpdateState.Error)
    }
  }, [])

  const install = useCallback(async () => {
    const id = ++runId.current
    lastAction.current = 'install'
    setError('')
    setDownloaded(0)
    setState(UpdateState.Downloading)
    const onProgress = new Channel<number>()
    onProgress.onmessage = bytes => { if (id === runId.current) setDownloaded(bytes) }
    try {
      // On success the app restarts, so this normally never resolves here.
      await invoke('install_update', { onProgress })
    } catch (err) {
      if (id !== runId.current) return
      setError(errorText(err))
      setState(UpdateState.Error)
    }
  }, [])

  useEffect(() => {
    let disposed = false
    let unlisten: (() => void) | undefined
    listen(CHECK_UPDATES_EVENT, () => { void check() })
      .then(fn => { if (disposed) fn(); else unlisten = fn })
      .catch(() => {})
    const onWindow = () => { void check() }
    window.addEventListener(CHECK_UPDATES_WINDOW_EVENT, onWindow)
    return () => {
      disposed = true
      unlisten?.()
      window.removeEventListener(CHECK_UPDATES_WINDOW_EVENT, onWindow)
    }
  }, [check])

  const downloading = state === UpdateState.Downloading
  const close = () => {
    if (downloading) return
    runId.current++
    setState(UpdateState.Closed)
  }
  const current = info?.current ? `v${info.current}` : ''

  return (
    <Dialog open={state !== UpdateState.Closed} onOpenChange={open => { if (!open) close() }}>
      <DialogContent
        showCloseButton={!downloading}
        onEscapeKeyDown={e => { if (downloading) e.preventDefault() }}
        onInteractOutside={e => { if (downloading) e.preventDefault() }}
      >
        <div data-testid="update-state" data-state={state} className="contents">
          {state === UpdateState.Checking && (
            <>
              <DialogHeader>
                <DialogTitle>Software update</DialogTitle>
                <DialogDescription className="flex items-center gap-2">
                  <Loader2 className="size-4 animate-spin" /> Checking…
                </DialogDescription>
              </DialogHeader>
            </>
          )}
          {state === UpdateState.UpToDate && (
            <>
              <DialogHeader>
                <DialogTitle className="flex items-center gap-2"><CheckCircle2 className="size-5 text-green-600" /> Software update</DialogTitle>
                <DialogDescription>{`Astonish is up to date (${current})`}</DialogDescription>
              </DialogHeader>
              <DialogFooter><Button onClick={close}>OK</Button></DialogFooter>
            </>
          )}
          {state === UpdateState.NotConfigured && (
            <>
              <DialogHeader>
                <DialogTitle>Software update</DialogTitle>
                <DialogDescription>Updates are not configured in this build.</DialogDescription>
              </DialogHeader>
              <DialogFooter><Button onClick={close}>OK</Button></DialogFooter>
            </>
          )}
          {state === UpdateState.Available && (
            <>
              <DialogHeader>
                <DialogTitle className="flex items-center gap-2"><Download className="size-5" />{`Version ${info?.version ?? ''} is available`}</DialogTitle>
                <DialogDescription>{current ? `You have ${current}.` : 'A new version of Astonish is available.'}</DialogDescription>
              </DialogHeader>
              {info?.notes && (
                <pre data-testid="update-notes" className="max-h-60 overflow-auto whitespace-pre-wrap rounded-md border bg-muted/40 p-3 text-xs font-sans">
                  {info.notes}
                </pre>
              )}
              <DialogFooter>
                <Button variant="outline" onClick={close}>Later</Button>
                <Button onClick={() => { void install() }}>Install and restart</Button>
              </DialogFooter>
            </>
          )}
          {state === UpdateState.Downloading && (
            <>
              <DialogHeader>
                <DialogTitle>{`Downloading version ${info?.version ?? ''}`}</DialogTitle>
                <DialogDescription className="flex items-center gap-2">
                  <Loader2 className="size-4 animate-spin" />
                  {downloaded > 0 ? `Downloaded ${formatBytes(downloaded)}…` : 'Starting download…'}
                </DialogDescription>
              </DialogHeader>
              <div
                role="progressbar"
                aria-label="Download progress"
                aria-valuenow={downloaded}
                className="h-1.5 w-full overflow-hidden rounded-full bg-muted"
              >
                <div className="h-full w-1/3 animate-pulse rounded-full bg-primary" />
              </div>
              <p className="text-xs text-muted-foreground">Astonish restarts when the update is installed.</p>
            </>
          )}
          {state === UpdateState.Error && (
            <>
              <DialogHeader>
                <DialogTitle className="flex items-center gap-2"><AlertCircle className="size-5 text-destructive" /> Update failed</DialogTitle>
                <DialogDescription>{error}</DialogDescription>
              </DialogHeader>
              <DialogFooter>
                <Button variant="outline" onClick={close}>Close</Button>
                <Button onClick={() => { void (lastAction.current === 'install' ? install() : check()) }}>Retry</Button>
              </DialogFooter>
            </>
          )}
        </div>
      </DialogContent>
    </Dialog>
  )
}
