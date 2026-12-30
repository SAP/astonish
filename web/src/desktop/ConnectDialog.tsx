import { useCallback, useEffect, useRef, useState } from 'react'
import { AlertCircle, Copy, ExternalLink, Loader2 } from 'lucide-react'

import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { EngineError, isEngineLost } from './localEngine'
import {
  cancelConnect, ConnectError, ConnectErrorCode, connectErrorText, ConnectStatus, fetchCliLogin, hostOf, pollConnect, reopenConnect,
  startConnect,
  type CliLogin, type ConnectStart, type PlatformInfo,
} from './localPlatform'

export const ConnectStep = {
  Server: 'server',
  Waiting: 'waiting',
} as const
export type ConnectStepId = typeof ConnectStep[keyof typeof ConnectStep]

export const POLL_MS = 1000
export const ENGINE_LOST_TEXT = 'The local engine stopped responding.'

export interface ConnectDialogProps {
  open: boolean
  /** Pre-fills the server address (Sign in again). */
  initialUrl?: string
  onOpenChange: (open: boolean) => void
  onConnected: (platform: PlatformInfo) => void
}

function failureText(err: unknown, host: string): string {
  if (isEngineLost(err)) return ENGINE_LOST_TEXT
  if (err instanceof ConnectError) return connectErrorText(err.code, host, err.message)
  return connectErrorText(ConnectErrorCode.Failed, host, err instanceof Error ? err.message : String(err))
}

/**
 * Signs the app in to an Astonish platform: the engine opens the system
 * browser at the platform's sign-in page and the dialog waits for the
 * result. "Continue as" reuses the terminal's server address; the browser
 * usually completes on its own when it is still signed in.
 */
export default function ConnectDialog({ open, initialUrl, onOpenChange, onConnected }: ConnectDialogProps) {
  const [step, setStep] = useState<ConnectStepId>(ConnectStep.Server)
  const [url, setUrl] = useState(initialUrl ?? '')
  const [cli, setCli] = useState<CliLogin | null>(null)
  const [starting, setStarting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [flow, setFlow] = useState<ConnectStart | null>(null)
  const [copied, setCopied] = useState(false)
  const [reopenError, setReopenError] = useState<string | null>(null)
  const flowRef = useRef<string | null>(null)
  const hostRef = useRef('')
  // Latest callbacks for the polling loop without restarting it.
  const handlers = useRef({ onConnected, onOpenChange })
  useEffect(() => { handlers.current = { onConnected, onOpenChange } })

  // Reset and read the CLI login each time the dialog opens.
  useEffect(() => {
    if (!open) return
    let cancelled = false
    setStep(ConnectStep.Server)
    setError(null)
    setFlow(null)
    setStarting(false)
    setCli(null)
    setUrl(initialUrl ?? '')
    fetchCliLogin()
      .then(c => {
        if (cancelled) return
        setCli(c)
        if (c && !initialUrl) setUrl(u => u || c.url)
      })
      .catch(() => {})
    return () => { cancelled = true }
  }, [open, initialUrl])

  const fail = useCallback((text: string) => {
    flowRef.current = null
    setFlow(null)
    setError(text)
    setStep(ConnectStep.Server)
  }, [])

  // Poll the pending flow once a second; stops on close, unmount or a new flow.
  const flowId = open ? flow?.flowId ?? null : null
  useEffect(() => {
    if (!flowId) return
    let stopped = false
    let timer: number | undefined
    const tick = async () => {
      try {
        const r = await pollConnect(flowId)
        if (stopped || flowRef.current !== flowId) return
        switch (r.status) {
          case ConnectStatus.Done:
            flowRef.current = null
            setFlow(null)
            if (r.platform) handlers.current.onConnected(r.platform)
            handlers.current.onOpenChange(false)
            return
          case ConnectStatus.Failed:
          case ConnectStatus.Expired: {
            const code = r.code || (r.status === ConnectStatus.Expired ? ConnectErrorCode.Timeout : ConnectErrorCode.Failed)
            fail(connectErrorText(code, hostRef.current, r.error))
            return
          }
          case ConnectStatus.Cancelled:
            flowRef.current = null
            setFlow(null)
            setStep(ConnectStep.Server)
            return
          default:
            timer = window.setTimeout(tick, POLL_MS)
        }
      } catch (err) {
        if (stopped || flowRef.current !== flowId) return
        fail(failureText(err, hostRef.current))
      }
    }
    timer = window.setTimeout(tick, POLL_MS)
    return () => { stopped = true; window.clearTimeout(timer) }
  }, [flowId, fail])

  const start = useCallback(async (target: string) => {
    const address = target.trim()
    if (!address || starting) return
    hostRef.current = hostOf(address)
    setStarting(true)
    setError(null)
    try {
      const f = await startConnect(address)
      flowRef.current = f.flowId
      setFlow(f)
      setCopied(false)
      setReopenError(null)
      setStep(ConnectStep.Waiting)
    } catch (err) {
      setError(failureText(err, hostRef.current))
    } finally {
      setStarting(false)
    }
  }, [starting])

  const cancel = useCallback(() => {
    const id = flowRef.current
    flowRef.current = null
    if (id) cancelConnect(id).catch(() => {})
    setFlow(null)
    setStep(ConnectStep.Server)
  }, [])

  const handleOpenChange = useCallback((next: boolean) => {
    if (!next && flowRef.current) cancel()
    onOpenChange(next)
  }, [cancel, onOpenChange])

  const copy = useCallback(() => {
    if (!flow) return
    navigator.clipboard?.writeText(flow.authorizeUrl).then(() => setCopied(true)).catch(() => {})
  }, [flow])

  // The engine opens the system browser; the webview cannot reach it itself.
  const reopen = useCallback(async () => {
    if (!flow) return
    const id = flow.flowId
    setReopenError(null)
    try {
      const { opened } = await reopenConnect(id)
      if (flowRef.current !== id) return
      setFlow(f => (f && f.flowId === id ? { ...f, opened } : f))
    } catch (err) {
      if (flowRef.current !== id) return
      // 409: the flow already finished; the next poll reports how.
      if (err instanceof EngineError && err.status === 409) return
      setReopenError(failureText(err, hostRef.current))
    }
  }, [flow])

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Connect to an Astonish platform</DialogTitle>
          <DialogDescription>Sign in to use your platform chats in this app. Local projects keep working without it.</DialogDescription>
        </DialogHeader>
        {step === ConnectStep.Server ? (
          <form className="flex flex-col gap-3" onSubmit={e => { e.preventDefault(); void start(url) }}>
            {error && (
              <Alert variant="destructive">
                <AlertCircle aria-hidden />
                <AlertDescription>
                  <span>{error}</span>
                  <Button type="button" variant="link" size="sm" className="h-auto p-0" onClick={() => setError(null)}>Try again</Button>
                </AlertDescription>
              </Alert>
            )}
            {cli && (
              <Button type="button" variant="outline" disabled={starting} onClick={() => { setUrl(cli.url); void start(cli.url) }}>
                Continue as {cli.email || 'your terminal account'} on {hostOf(cli.url)}
              </Button>
            )}
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="connect-server-url">Server address</Label>
              <Input id="connect-server-url" autoFocus value={url} placeholder="https://astonish.example.com"
                autoComplete="url" spellCheck={false} onChange={e => setUrl(e.target.value)} />
            </div>
            <DialogFooter>
              <Button type="button" variant="ghost" onClick={() => handleOpenChange(false)}>Close</Button>
              <Button type="submit" disabled={!url.trim() || starting}>
                {starting && <Loader2 className="animate-spin" aria-hidden />} Continue
              </Button>
            </DialogFooter>
          </form>
        ) : (
          <div className="flex flex-col gap-3">
            <p className="flex items-center gap-2 text-sm text-foreground">
              <Loader2 className="size-4 animate-spin text-primary" aria-hidden /> Finish signing in in your browser…
            </p>
            {flow && !flow.opened && (
              <p className="text-sm text-muted-foreground">Your browser did not open. Open the sign-in page:</p>
            )}
            {flow && (
              <div className="flex items-center gap-2">
                <Input readOnly aria-label="Sign-in link" value={flow.authorizeUrl} className="text-xs" onFocus={e => e.currentTarget.select()} />
                <Button type="button" variant="outline" size="sm" onClick={copy}>
                  <Copy aria-hidden /> {copied ? 'Copied' : 'Copy'}
                </Button>
                <Button type="button" variant="outline" size="sm" onClick={() => { void reopen() }}>
                  <ExternalLink aria-hidden /> Open again
                </Button>
              </div>
            )}
            {reopenError && <p role="alert" className="text-sm text-destructive">{reopenError}</p>}
            <DialogFooter>
              <Button type="button" variant="ghost" onClick={cancel}>Cancel</Button>
            </DialogFooter>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}
