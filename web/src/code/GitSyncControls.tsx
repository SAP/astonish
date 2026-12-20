import { useCallback, useEffect, useRef, useState } from 'react'
import { ArrowDown, ArrowUp, FolderGit2, GitBranch, Loader2 } from 'lucide-react'

import { fetchCodeGitStatus, pullCodeSession, pushCodeSession, type CodeGitStatus } from '@/api/code'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { cn } from '@/lib/utils'
import GitHubConnect from './GitHubConnect'

export interface GitSyncControlsProps {
  sessionId: string
  /** Re-read after each agent turn: the agent may commit or push. */
  refreshSignal: number
  disabled?: boolean
  /** Called after a successful push or pull (other git views refresh). */
  onSynced?: () => void
}

/**
 * Push / Pull for a project session. The status comes from the container's
 * own checkout, so it matches `git status` in the terminal and what the
 * agent sees; pushes and pulls run on the server (the container holds no
 * GitHub credentials).
 */
export default function GitSyncControls({ sessionId, refreshSignal, disabled, onSynced }: GitSyncControlsProps) {
  const [status, setStatus] = useState<CodeGitStatus | null>(null)
  const [busy, setBusy] = useState<null | 'push' | 'pull'>(null)
  const [error, setError] = useState<string | null>(null)
  // Set when GitHub rejected the request for lack of a (valid) sign-in; the
  // connect card opens and the action is retried once connected.
  const [connectFor, setConnectFor] = useState<null | 'push' | 'pull'>(null)
  const retry = useRef<null | 'push' | 'pull'>(null)

  const load = useCallback(async () => {
    try {
      setStatus(await fetchCodeGitStatus(sessionId))
    } catch {
      // Status is advisory; the buttons still work.
    }
  }, [sessionId])

  useEffect(() => { void load() }, [load, refreshSignal])

  // Terminal commits don't emit events; re-read periodically while visible.
  useEffect(() => {
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'visible') void load()
    }, 15000)
    return () => window.clearInterval(timer)
  }, [load])

  const run = async (kind: 'push' | 'pull') => {
    setBusy(kind)
    setError(null)
    try {
      setStatus(kind === 'push' ? await pushCodeSession(sessionId) : await pullCodeSession(sessionId))
      onSynced?.()
    } catch (err) {
      const withStatus = err as Error & { status?: CodeGitStatus }
      if (withStatus.status) setStatus(withStatus.status)
      if (/connect github/i.test(withStatus.message)) setConnectFor(kind)
      else setError(withStatus.message)
    } finally {
      setBusy(null)
    }
  }

  // Retry the action that needed a sign-in once the connect card closes.
  useEffect(() => {
    if (connectFor !== null || !retry.current) return
    const kind = retry.current
    retry.current = null
    void run(kind)
  }, [connectFor]) // eslint-disable-line react-hooks/exhaustive-deps

  if (!status?.linked) return null
  const pending = status.ahead > 0 || status.dirty > 0
  const needsConnect = status.githubConnected === false
  return (
    <span className="inline-flex items-center gap-1" data-testid="git-sync">
      <span className="hidden items-center gap-1 font-mono text-[11px] text-muted-foreground md:inline-flex" title={status.message || `${status.branch} · ${status.dirty} uncommitted`}>
        <GitBranch className="size-3" aria-hidden />{status.branch || 'main'}
        <span aria-label={`${status.ahead} ahead`} className={cn(status.ahead > 0 && 'text-foreground')}>↑{status.ahead}</span>
        <span aria-label={`${status.behind} behind`} className={cn(status.behind > 0 && 'text-foreground')}>↓{status.behind}</span>
        {status.dirty > 0 && <span title="Uncommitted changes">•{status.dirty}</span>}
      </span>
      {needsConnect ? (
        <Button size="sm" variant="outline" onClick={() => setConnectFor(status.ahead > 0 || status.dirty > 0 ? 'push' : 'pull')}
          disabled={busy !== null} title="Sign in to GitHub so this session can push and pull">
          <FolderGit2 className="size-3.5" aria-hidden /> Connect GitHub{status.ahead > 0 ? ' to push' : ''}
        </Button>
      ) : (<>
      <Button size="sm" variant="ghost" onClick={() => { void run('pull') }} disabled={disabled || busy !== null}
        title="Fetch GitHub and fast-forward this session">
        {busy === 'pull' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <ArrowDown className="size-3.5" aria-hidden />} Pull
      </Button>
      <Button size="sm" variant={pending ? 'outline' : 'ghost'} onClick={() => { void run('push') }} disabled={disabled || busy !== null}
        title={status.dirty > 0 ? 'Commit pending changes and push to GitHub' : 'Push to GitHub'}>
        {busy === 'push' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <ArrowUp className="size-3.5" aria-hidden />} Push
      </Button>
      </>)}
      <Dialog open={connectFor !== null} onOpenChange={open => { if (!open) setConnectFor(null) }}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>Connect GitHub</DialogTitle>
            <DialogDescription>
              Sign in to GitHub so this session can {connectFor ?? 'sync'}.
              {connectFor === 'push' && ' Pending commits are pushed as soon as you approve.'}
            </DialogDescription>
          </DialogHeader>
          <GitHubConnect host={status.gitHost} onConnected={() => {
            retry.current = connectFor
            setConnectFor(null)
          }} />
        </DialogContent>
      </Dialog>
      {error && <span className="max-w-xs truncate text-xs text-destructive" role="alert" title={error}>{error}</span>}
    </span>
  )
}
