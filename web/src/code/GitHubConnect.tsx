import { useEffect, useRef, useState } from 'react'
import { AlertCircle, FolderGit2, KeyRound, Loader2, RotateCcw } from 'lucide-react'

import {
  completeGitHubSignIn, connectGitHubToken, disconnectGitHub, fetchGitHubStatus, startGitHubSignIn,
  type CodeGitHubStatus,
} from '@/api/code'
import { closeQuietly, isSafeAuthorizeURL, openSignInPopup, waitForOAuthRelay } from '@/components/plugins/usePluginConnect'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { buildPath } from '@/hooks/useHashRouter'
import BrowserOnlyNotice from './BrowserOnlyNotice'
import { useCodeHost } from './codeHost'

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
  | { kind: 'signing' }
  | { kind: 'connected'; login: string }
  | { kind: 'failed'; message: string }

type Target = { host: string; label: string; oauth: boolean; plugin?: string; unavailable?: string }

function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/**
 * Connect card for one GitHub host: sign-in with GitHub in a popup, through the
 * OAuth app an administrator set up for the GitHub plugin (server's default host
 * only), or a personal access token. The token never leaves the server.
 */
export default function GitHubConnect({ onConnected, onDisconnected, host, newHost = false }: GitHubConnectProps) {
  const [phase, setPhase] = useState<Phase>(newHost ? { kind: 'idle' } : { kind: 'loading' })
  const [target, setTarget] = useState<Target>({ host: host ?? '', label: '', oauth: false })
  const [usePAT, setUsePAT] = useState(newHost)
  const [url, setUrl] = useState('')
  const [token, setToken] = useState('')
  const [saving, setSaving] = useState(false)
  const [patError, setPatError] = useState<string | null>(null)
  const alive = useRef(true)
  const signInAbort = useRef<AbortController | null>(null)
  const onConnectedRef = useRef(onConnected)
  const { credentials } = useCodeHost()
  useEffect(() => { onConnectedRef.current = onConnected }, [onConnected])

  useEffect(() => {
    alive.current = true
    if (!newHost) {
      fetchGitHubStatus(host)
        .then((s: CodeGitHubStatus) => {
          if (!alive.current) return
          const t = { host: s.host || host || '', label: s.label || '', oauth: !!s.configured, plugin: s.signInPlugin, unavailable: s.signInUnavailable }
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
    return () => {
      alive.current = false
      signInAbort.current?.abort()
      signInAbort.current = null
    }
  }, [host, newHost])

  /** Runs the popup sign-in. Must be called synchronously from the click handler. */
  const signIn = async () => {
    // Opened synchronously so the browser attributes it to the click.
    const popup = openSignInPopup()
    if (!popup) {
      setPhase({ kind: 'failed', message: 'Allow pop-ups to sign in with GitHub.' })
      return
    }
    signInAbort.current?.abort()
    const abort = new AbortController()
    signInAbort.current = abort
    setPhase({ kind: 'signing' })
    try {
      let start
      try {
        start = await startGitHubSignIn()
      } catch (err) {
        if (alive.current && !abort.signal.aborted) setPhase({ kind: 'failed', message: errorText(err) })
        return
      }
      if (!alive.current || abort.signal.aborted) return
      if (!isSafeAuthorizeURL(start.authorizeUrl)) {
        setPhase({ kind: 'failed', message: 'The GitHub sign-in address is not secure.' })
        return
      }
      popup.location.href = start.authorizeUrl
      const r = await waitForOAuthRelay(popup, start.state, abort.signal)
      closeQuietly(popup)
      if (!alive.current) return
      if (r.kind === 'closed' || r.kind === 'aborted') {
        setPhase({ kind: 'idle' })
        return
      }
      if (r.kind === 'timeout') {
        setPhase({ kind: 'failed', message: 'Sign-in timed out. Try again.' })
        return
      }
      const msg = r.data
      if (msg.error) {
        await completeGitHubSignIn(msg.state, '', msg.error, msg.error_description || undefined).catch(() => undefined)
        if (alive.current) setPhase({ kind: 'failed', message: msg.error_description || `GitHub sign-in was not completed: ${msg.error}` })
        return
      }
      try {
        const res = await completeGitHubSignIn(msg.state, msg.code)
        if (!alive.current) return
        setPhase({ kind: 'connected', login: res.login || '' })
        onConnectedRef.current(res.login || '', target.host)
      } catch (err) {
        if (alive.current) setPhase({ kind: 'failed', message: errorText(err) })
      }
    } finally {
      closeQuietly(popup)
      if (signInAbort.current === abort) signInAbort.current = null
    }
  }

  const cancelSignIn = () => {
    signInAbort.current?.abort()
    signInAbort.current = null
    setPhase({ kind: 'idle' })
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
        {credentials && <button type="button" onClick={() => { void disconnect() }} className="ml-auto text-xs text-muted-foreground hover:text-foreground hover:underline">
          Disconnect
        </button>}
      </div>
    )
  }

  if (!credentials) {
    // Sign-in, tokens and disconnect stay in the browser; the status above still shows.
    return (
      <BrowserOnlyNotice
        inline
        action="Manage in browser"
        what="GitHub connections"
        message={`${label} is not connected. Manage GitHub connections in the browser.`}
        route={buildPath('code', { subView: 'import' })}
      />
    )
  }

  if (phase.kind === 'signing') {
    return (
      <div className="space-y-3 rounded-lg border border-border px-4 py-4">
        <p className="flex items-center gap-2 text-sm text-muted-foreground" role="status">
          <Loader2 className="size-4 animate-spin text-primary" aria-hidden />
          Finish signing in in the GitHub window…
        </p>
        <Button type="button" variant="ghost" className="w-full" onClick={cancelSignIn}>
          Cancel
        </Button>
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
        {!newHost && target.unavailable && (
          <p className="text-xs text-muted-foreground" data-testid="github-signin-unavailable">
            {target.unavailable}
          </p>
        )}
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
        Uses the sign-in your administrator set up for the {target.plugin || 'GitHub'} plugin. Your token stays on the Astonish server.
      </p>
      {error && (
        <p className="flex items-start gap-2 text-sm text-destructive" role="alert">
          <AlertCircle className="mt-0.5 size-4 shrink-0" aria-hidden />
          {error}
        </p>
      )}
      <Button onClick={() => { void signIn() }} className="w-full">
        {phase.kind === 'failed' ? <RotateCcw aria-hidden /> : <FolderGit2 aria-hidden />}
        {phase.kind === 'failed' ? 'Try again' : 'Sign in with GitHub'}
      </Button>
      <button type="button" onClick={() => setUsePAT(true)} className="w-full text-center text-xs text-muted-foreground hover:text-foreground hover:underline">
        Use a personal access token instead
      </button>
    </div>
  )
}
