import { useEffect, useRef, useState } from 'react'
import { AlertCircle, Check, Copy, ExternalLink, FolderGit2, Loader2, RotateCcw } from 'lucide-react'

import {
  disconnectGitHub, fetchGitHubStatus, pollGitHubDevice, startGitHubDevice,
  type CodeDeviceStart, type CodeGitHubStatus,
} from '@/api/code'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'

export interface GitHubConnectProps {
  onConnected: (login: string) => void
  /** Called after the user disconnects. */
  onDisconnected?: () => void
}

const NOT_CONFIGURED = "GitHub isn't configured on this Astonish server — set ASTONISH_GITHUB_CLIENT_ID to your GitHub Enterprise OAuth App"

type Phase =
  | { kind: 'loading' }
  | { kind: 'not-configured'; message: string }
  | { kind: 'idle'; error?: string }
  | { kind: 'starting' }
  | { kind: 'awaiting'; device: CodeDeviceStart }
  | { kind: 'connected'; login: string }
  | { kind: 'failed'; message: string }

function phaseFromStatus(status: CodeGitHubStatus): Phase {
  if (!status.configured) return { kind: 'not-configured', message: status.error || NOT_CONFIGURED }
  if (status.connected) return { kind: 'connected', login: status.login || '' }
  return { kind: 'idle', error: status.error }
}

/** Connect card for GitHub's OAuth device flow. The token never leaves the server. */
export default function GitHubConnect({ onConnected, onDisconnected }: GitHubConnectProps) {
  const [phase, setPhase] = useState<Phase>({ kind: 'loading' })
  const [copied, setCopied] = useState(false)
  const timer = useRef<number | null>(null)
  const alive = useRef(true)

  const clearTimer = () => {
    if (timer.current !== null) window.clearTimeout(timer.current)
    timer.current = null
  }

  useEffect(() => {
    alive.current = true
    fetchGitHubStatus()
      .then(s => {
        if (!alive.current) return
        const next = phaseFromStatus(s)
        setPhase(next)
        if (next.kind === 'connected') onConnected(next.login)
      })
      .catch(err => { if (alive.current) setPhase({ kind: 'idle', error: err instanceof Error ? err.message : String(err) }) })
    return () => { alive.current = false; clearTimer() }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- load once on mount
  }, [])

  const onConnectedRef = useRef(onConnected)
  useEffect(() => { onConnectedRef.current = onConnected }, [onConnected])

  /** Polls every `interval` seconds until the request resolves or the card unmounts. */
  const schedulePoll = (device: CodeDeviceStart) => {
    const tick = async () => {
      try {
        const res = await pollGitHubDevice()
        if (!alive.current) return
        if (res.status === 'connected') {
          setPhase({ kind: 'connected', login: res.login || '' })
          onConnectedRef.current(res.login || '')
        } else if (res.status === 'expired') {
          setPhase({ kind: 'failed', message: 'The code expired before it was approved.' })
        } else if (res.status === 'denied') {
          setPhase({ kind: 'failed', message: 'The request was denied on GitHub.' })
        } else if (res.status === 'failed') {
          setPhase({ kind: 'failed', message: res.error || 'GitHub sign-in failed' })
        } else {
          timer.current = window.setTimeout(() => { void tick() }, delay)
        }
      } catch (err) {
        if (alive.current) setPhase({ kind: 'failed', message: err instanceof Error ? err.message : String(err) })
      }
    }
    const delay = Math.max(1, device.interval || 5) * 1000
    clearTimer()
    timer.current = window.setTimeout(() => { void tick() }, delay)
  }

  const start = async () => {
    setPhase({ kind: 'starting' })
    try {
      const device = await startGitHubDevice()
      if (!alive.current) return
      setPhase({ kind: 'awaiting', device })
      schedulePoll(device)
    } catch (err) {
      if (!alive.current) return
      const message = err instanceof Error ? err.message : String(err)
      setPhase(message.includes('ASTONISH_GITHUB_CLIENT_ID')
        ? { kind: 'not-configured', message }
        : { kind: 'failed', message })
    }
  }

  const disconnect = async () => {
    try {
      await disconnectGitHub()
      if (!alive.current) return
      setPhase({ kind: 'idle' })
      onDisconnected?.()
    } catch (err) {
      if (alive.current) setPhase({ kind: 'failed', message: err instanceof Error ? err.message : String(err) })
    }
  }

  const copy = async (code: string) => {
    try {
      await navigator.clipboard.writeText(code)
      setCopied(true)
      window.setTimeout(() => { if (alive.current) setCopied(false) }, 2000)
    } catch { /* clipboard unavailable */ }
  }

  if (phase.kind === 'loading') {
    return (
      <div className="space-y-2" data-testid="github-connect-loading" aria-busy="true">
        <Skeleton className="h-4 w-40" />
        <Skeleton className="h-9 w-full" />
      </div>
    )
  }

  if (phase.kind === 'not-configured') {
    return (
      <div className="rounded-lg border border-border bg-muted/50 px-4 py-3 text-sm text-muted-foreground" role="status">
        {phase.message}
      </div>
    )
  }

  if (phase.kind === 'connected') {
    return (
      <div className="flex items-center gap-2 text-sm">
        <FolderGit2 className="size-4 text-muted-foreground" aria-hidden />
        <span className="text-foreground">Connected as @{phase.login}</span>
        <button type="button" onClick={() => { void disconnect() }} className="ml-auto text-xs text-muted-foreground hover:text-foreground hover:underline">
          Disconnect
        </button>
      </div>
    )
  }

  if (phase.kind === 'awaiting') {
    const { device } = phase
    return (
      <div className="space-y-3 rounded-lg border border-border px-4 py-4">
        <p className="text-sm text-muted-foreground">Enter this code on GitHub to connect Astonish:</p>
        <div className="flex items-center gap-2">
          <code className="flex-1 rounded-md bg-muted px-3 py-2 text-center font-mono text-2xl tracking-widest text-foreground" data-testid="github-user-code">
            {device.userCode}
          </code>
          <Button variant="outline" size="sm" onClick={() => { void copy(device.userCode) }} aria-label="Copy code">
            {copied ? <Check aria-hidden /> : <Copy aria-hidden />}
            {copied ? 'Copied' : 'Copy'}
          </Button>
        </div>
        <Button asChild className="w-full">
          <a href={device.verificationUri} target="_blank" rel="noopener noreferrer">
            <ExternalLink aria-hidden />
            Open {device.verificationUri.replace(/^https?:\/\//, '')}
          </a>
        </Button>
        <p className="flex items-center gap-2 text-xs text-muted-foreground" role="status">
          <Loader2 className="size-3.5 animate-spin text-primary" aria-hidden />
          Waiting for approval…
        </p>
      </div>
    )
  }

  const error = phase.kind === 'failed' ? phase.message : phase.kind === 'idle' ? phase.error : undefined
  return (
    <div className="space-y-3 rounded-lg border border-border px-4 py-4">
      <p className="text-sm text-muted-foreground">
        Astonish signs in with GitHub's device flow. Your token stays on the Astonish server.
      </p>
      {error && (
        <p className="flex items-start gap-2 text-sm text-destructive" role="alert">
          <AlertCircle className="mt-0.5 size-4 shrink-0" aria-hidden />
          {error}
        </p>
      )}
      <Button onClick={() => { void start() }} disabled={phase.kind === 'starting'} className="w-full">
        {phase.kind === 'starting' ? <Loader2 className="animate-spin" aria-hidden /> : phase.kind === 'failed' ? <RotateCcw aria-hidden /> : <FolderGit2 aria-hidden />}
        {phase.kind === 'failed' ? 'Try again' : 'Connect GitHub'}
      </Button>
    </div>
  )
}
