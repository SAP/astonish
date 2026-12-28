import { useCallback, useEffect, useState } from 'react'
import { Loader2, Terminal, X } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { CliInstallError, EngineError, fetchCliStatus, installCli, type CliStatus } from './localEngine'

export const CliBannerState = {
  Hidden: 'hidden',
  Offer: 'offer',
  Installing: 'installing',
  ConfirmReplace: 'confirm-replace',
  Installed: 'installed',
  Cancelled: 'cancelled',
  Error: 'error',
  UsingOther: 'using-other',
} as const
export type CliBannerStateId = typeof CliBannerState[keyof typeof CliBannerState]

export const CLI_BANNER_DISMISSED_KEY = 'astonish-desktop-cli-banner-dismissed'

function isDismissed(): boolean {
  try {
    return window.localStorage.getItem(CLI_BANNER_DISMISSED_KEY) === '1'
  } catch {
    return false
  }
}

function initialState(status: CliStatus): CliBannerStateId {
  if (status.isBundledLink) return CliBannerState.Hidden
  if (status.onPath) return CliBannerState.UsingOther
  return CliBannerState.Offer
}

export default function CliInstallBanner() {
  const [state, setState] = useState<CliBannerStateId>(CliBannerState.Hidden)
  const [status, setStatus] = useState<CliStatus | null>(null)
  const [error, setError] = useState('')

  useEffect(() => {
    let cancelled = false
    fetchCliStatus()
      .then(s => {
        if (cancelled) return
        setStatus(s)
        const next = initialState(s)
        setState(next !== CliBannerState.Hidden && isDismissed() ? CliBannerState.Hidden : next)
      })
      .catch(() => { /* banner is optional */ })
    return () => { cancelled = true }
  }, [])

  const install = useCallback(async (replace: boolean) => {
    setState(CliBannerState.Installing)
    setError('')
    try {
      const s = await installCli({ replace })
      setStatus(s)
      setState(CliBannerState.Installed)
    } catch (err) {
      if (err instanceof EngineError) {
        if (err.code === CliInstallError.TargetIsFile) {
          const st = err.body.status as CliStatus | undefined
          if (st) setStatus(st)
          setState(CliBannerState.ConfirmReplace)
          return
        }
        if (err.code === CliInstallError.Cancelled) { setState(CliBannerState.Cancelled); return }
        if (err.code === CliInstallError.UnsupportedOs) { setState(CliBannerState.Hidden); return }
      }
      setError(err instanceof Error ? err.message : String(err))
      setState(CliBannerState.Error)
    }
  }, [])

  const dismiss = useCallback(() => {
    try { window.localStorage.setItem(CLI_BANNER_DISMISSED_KEY, '1') } catch { /* ignore */ }
    setState(CliBannerState.Hidden)
  }, [])

  if (state === CliBannerState.Hidden) return null

  const dismissible = state === CliBannerState.Offer || state === CliBannerState.UsingOther
  return (
    <div role="region" aria-label="astonish command" className="flex items-center gap-3 border-b border-border bg-card/60 px-4 py-2.5 text-sm">
      <Terminal className="size-4 shrink-0 text-muted-foreground" aria-hidden />
      <div className="min-w-0 flex-1">
        {state === CliBannerState.Offer && (
          <span>Install the astonish command to use <code>astonish code</code> in your terminal with the same configuration.</span>
        )}
        {state === CliBannerState.UsingOther && (
          <span className="text-muted-foreground">
            Terminal uses astonish at {status?.pathBinary}{status?.pathVersion ? ` (${status.pathVersion})` : ''}.
          </span>
        )}
        {state === CliBannerState.Installing && (
          <span className="flex items-center gap-2 text-muted-foreground"><Loader2 className="size-4 animate-spin" aria-hidden /> Installing the astonish command…</span>
        )}
        {state === CliBannerState.ConfirmReplace && (
          <span>{status?.targetPath || '/usr/local/bin/astonish'} already exists and is not managed by Astonish Desktop. Replace it?</span>
        )}
        {state === CliBannerState.Installed && (
          <span>Installed. Open a new terminal and run <code>astonish code</code>.</span>
        )}
        {state === CliBannerState.Cancelled && <span className="text-muted-foreground">Installation cancelled.</span>}
        {state === CliBannerState.Error && <span className="text-destructive">Could not install the astonish command: {error}</span>}
      </div>
      <div className="flex shrink-0 items-center gap-2">
        {state === CliBannerState.Offer && <Button size="sm" onClick={() => install(false)}>Install</Button>}
        {state === CliBannerState.ConfirmReplace && (
          <>
            <Button size="sm" variant="destructive" onClick={() => install(true)}>Replace</Button>
            <Button size="sm" variant="outline" onClick={() => setState(CliBannerState.Offer)}>Cancel</Button>
          </>
        )}
        {state === CliBannerState.Cancelled && <Button size="sm" variant="outline" onClick={() => install(false)}>Install again</Button>}
        {state === CliBannerState.Error && <Button size="sm" variant="outline" onClick={() => install(false)}>Retry</Button>}
        {state === CliBannerState.Installed && (
          <Button size="icon-sm" variant="ghost" aria-label="Close" onClick={() => setState(CliBannerState.Hidden)}><X /></Button>
        )}
        {dismissible && (
          <Button size="icon-sm" variant="ghost" aria-label="Dismiss" onClick={dismiss}><X /></Button>
        )}
      </div>
    </div>
  )
}
