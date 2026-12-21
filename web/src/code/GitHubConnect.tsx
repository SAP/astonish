import { useEffect, useRef, useState } from 'react'
import { AlertCircle, Check, Copy, ExternalLink, FolderGit2, KeyRound, Loader2, RotateCcw } from 'lucide-react'

import {
  connectGitHubToken, disconnectGitHub, fetchGitHubStatus, pollGitHubDevice, startGitHubDevice,
  type CodeDeviceStart, type CodeGitHubStatus,
} from '@/api/code'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { safeHttpUrl } from './safeUrl'

export interface GitHubConnectProps {
  /** Called once the host is connected (also on mount when it already is). */
  onConnected: (login: string, host: string) => void
  /** Called after the user disconnects. */
  onDisconnected?: () => void
  /** GitHub host (normalized web URL). Default: the server's default host. */
  host?: string
  /** Connect a GitHub server not yet known: token form with an editable URL. */
  newHost?: boolean
}

type Phase =
  | { kind: 'loading' }
  | { kind: 'idle'; error?: string }
  | { kind: 'starting' }
  | { kind: 'awaiting'; device: CodeDeviceStart }
  | { kind: 'connected'; login: string }
  | { kind: 'failed'; message: string }

type Target = { host: string; label: string; oauth: boolean }

function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/**
 * Connect card for one GitHub host: the OAuth device flow (server's default
 * host only) or a personal access token. The token never leaves the server.
 */
export default function GitHubConnect({ onConnected, onDisconnected, host, newHost = false }: GitHubConnectProps) {
  const [phase, setPhase] = useState<Phase>(newHost ? { kind: 'idle' } : { kind: 'loading' })
  const [target, setTarget] = useState<Target>({ host: host ?? '', label: '', oauth: false })
  const [usePAT, setUsePAT] = useState(newHost)
  const [url, setUrl] = useState('')
  const [token, setToken] = useState('')
  const [saving, setSaving] = useState(false)
  const [patError, setPatError] = useState<string | null>(null)
  const [copied, setCopied] = useState(false)
  const timer = useRef<number | null>(null)
  const alive = useRef(true)
  const onConnectedRef = useRef(onConnected)
  useEffect(() => { onConnectedRef.current = onConnected }, [onConnected])

  const clearTimer = () => {
    if (timer.current !== null) window.clearTimeout(timer.current)
    timer.current = null
  }

  useEffect(() => {
    alive.current = true
    if (!newHost) {
      fetchGitHubStatus(host)
        .then((s: CodeGitHubStatus) => {
          if (!alive.current) return
          const t = { host: s.host || host || '', label: s.label || '', oauth: !!s.configured }
          setTarget(t)
          if (!t.oauth) setUsePAT(true)
          if (s.connected) {
            setPhase({ kind: 'connected', login: s.login || '' })
            onConnectedRef.current(s.login || '', t.host)
          } else {
            setPhase({ kind: 'idle', error: s.error })
          }
        })
        .catch(err => { if (alive.current) { setUsePAT(true); setPhase({ kind: 'idle', error: errorText(err) }) } })
    }
    return () => { alive.current = false; clearTimer() }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- load once per host
  }, [host, newHost])

  /** Polls every `interval` seconds until the request resolves or the card unmounts. */
  const schedulePoll = (device: CodeDeviceStart) => {
    const tick = async () => {
      try {
        const res = await pollGitHubDevice()
        if (!alive.current) return
        if (res.status === 'connected') {
          setPhase({ kind: 'connected', login: res.login || '' })
          onConnectedRef.current(res.login || '', target.host)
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
        if (alive.current) setPhase({ kind: 'failed', message: errorText(err) })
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
      setPhase({ kind: 'failed', message: errorText(err) })
    }
  }

  const saveToken = async () => {
    if (!token.trim() || saving) return
    setSaving(true)
    setPatError(null)
    try {
      const conn = await connectGitHubToken(token.trim(), newHost ? url.trim() : target.host || undefined)
      if (!alive.current) return
      setToken('')
      setTarget(t => ({ ...t, host: conn.host, label: conn.label }))
      setPhase({ kind: 'connected', login: conn.login || '' })
      onConnectedRef.current(conn.login || '', conn.host)
    } catch (err) {
      if (alive.current) setPatError(errorText(err))
    } finally {
      if (alive.current) setSaving(false)
    }
  }

  const disconnect = async () => {
    try {
      await disconnectGitHub(target.host || undefined)
      if (!alive.current) return
      setPhase({ kind: 'idle' })
      if (!target.oauth) setUsePAT(true)
      onDisconnected?.()
    } catch (err) {
      if (alive.current) setPhase({ kind: 'failed', message: errorText(err) })
    }
  }

  const copy = async (code: string) => {
    try {
      await navigator.clipboard.writeText(code)
      setCopied(true)
      window.setTimeout(() => { if (alive.current) setCopied(false) }, 2000)
    } catch { /* clipboard unavailable */ }
  }

  const label = target.label || 'GitHub'

  if (phase.kind === 'loading') {
    return (
      <div className="space-y-2" data-testid="github-connect-loading" aria-busy="true">
        <Skeleton className="h-4 w-40" />
        <Skeleton className="h-9 w-full" />
      </div>
    )
  }

  if (phase.kind === 'connected') {
    return (
      <div className="flex items-center gap-2 text-sm">
        <FolderGit2 className="size-4 text-muted-foreground" aria-hidden />
        <span className="text-foreground">Connected as @{phase.login}</span>
        {target.label && <span className="text-xs text-muted-foreground">on {target.label}</span>}
        <button type="button" onClick={() => { void disconnect() }} className="ml-auto text-xs text-muted-foreground hover:text-foreground hover:underline">
          Disconnect
        </button>
      </div>
    )
  }

  if (phase.kind === 'awaiting') {
    const { device } = phase
    const verificationHref = safeHttpUrl(device.verificationUri)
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
        {verificationHref ? (
          <Button asChild className="w-full">
            <a href={verificationHref} target="_blank" rel="noopener noreferrer">
              <ExternalLink aria-hidden />
              Open {verificationHref.replace(/^https?:\/\//, '')}
            </a>
          </Button>
        ) : (
          <p className="text-center text-sm text-muted-foreground" data-testid="github-verification-uri">{device.verificationUri}</p>
        )}
        <p className="flex items-center gap-2 text-xs text-muted-foreground" role="status">
          <Loader2 className="size-3.5 animate-spin text-primary" aria-hidden />
          Waiting for approval…
        </p>
      </div>
    )
  }

  const error = phase.kind === 'failed' ? phase.message : phase.kind === 'idle' ? phase.error : undefined

  if (usePAT) {
    return (
      <form
        className="space-y-3 rounded-lg border border-border px-4 py-4"
        aria-label="Connect with a personal access token"
        onSubmit={e => { e.preventDefault(); void saveToken() }}
      >
        <p className="text-sm text-muted-foreground">
          {newHost
            ? 'Connect another GitHub server with a personal access token.'
            : `Connect ${label} with a personal access token.`}{' '}
          It needs the <code className="font-mono text-xs">repo</code> scope (classic token) or read and write access to contents and pull requests (fine-grained token). It stays on the Astonish server.
        </p>
        {newHost && (
          <div className="grid gap-1.5">
            <Label htmlFor="github-pat-url">GitHub server URL</Label>
            <Input
              id="github-pat-url"
              value={url}
              onChange={e => { setUrl(e.target.value); setPatError(null) }}
              placeholder="https://github.example.com"
              autoComplete="off"
              required
            />
          </div>
        )}
        <div className="grid gap-1.5">
          <Label htmlFor="github-pat-token">Personal access token</Label>
          <Input
            id="github-pat-token"
            type="password"
            value={token}
            onChange={e => { setToken(e.target.value); setPatError(null) }}
            autoComplete="off"
            spellCheck={false}
          />
        </div>
        {(patError || error) && (
          <p className="flex items-start gap-2 text-sm text-destructive" role="alert">
            <AlertCircle className="mt-0.5 size-4 shrink-0" aria-hidden />
            {patError || error}
          </p>
        )}
        <div className="flex items-center gap-2">
          <Button type="submit" disabled={saving || !token.trim() || (newHost && !url.trim())} className="flex-1">
            {saving ? <Loader2 className="animate-spin" aria-hidden /> : <KeyRound aria-hidden />}
            Connect with token
          </Button>
          {target.oauth && !newHost && (
            <Button type="button" variant="ghost" onClick={() => { setUsePAT(false); setPatError(null) }}>
              Sign in with GitHub instead
            </Button>
          )}
        </div>
      </form>
    )
  }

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
      <button type="button" onClick={() => setUsePAT(true)} className="w-full text-center text-xs text-muted-foreground hover:text-foreground hover:underline">
        Use a personal access token instead
      </button>
    </div>
  )
}
