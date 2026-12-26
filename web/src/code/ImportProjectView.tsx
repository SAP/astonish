import { useEffect, useMemo, useState } from 'react'
import { AlertCircle, Download, FolderGit2, Loader2, Lock, Search } from 'lucide-react'

import {
  CodeApiError, fetchGitHubOwners, importCodeProject, listGitHubRepos,
  type CodeGitHubRepo, type CodeOwner,
} from '@/api/code'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { buildPath } from '@/hooks/useHashRouter'
import { cn } from '@/lib/utils'
import GitHostPicker, { ADD_GIT_HOST } from './GitHostPicker'
import GitHubConnect from './GitHubConnect'

export interface ImportProjectViewProps {
  onNavigate: (path: string) => void
  /** Called after a project is created so the sidebar list refreshes. */
  onChanged?: () => void
}

const FULL_NAME = /^([A-Za-z0-9-]{1,39})\/([A-Za-z0-9._-]{1,100})$/
const SELECT_CLASS = 'h-9 w-full rounded-md border border-input bg-transparent px-3 text-sm text-foreground shadow-xs outline-none focus-visible:ring-2 focus-visible:ring-ring/50'

type Repos =
  | { kind: 'loading' }
  | { kind: 'error'; message: string }
  | { kind: 'ready'; repos: CodeGitHubRepo[] }

function messageOf(err: unknown): string {
  if (err instanceof CodeApiError && err.status === 428) return 'Connect GitHub to import a repository.'
  return err instanceof Error ? err.message : String(err)
}

/** Import an existing GitHub repository as a Code project (#/code/import). */
export default function ImportProjectView({ onNavigate, onChanged }: ImportProjectViewProps) {
  // GitHub server ('' until the picker loads = the server's default host).
  const [host, setHost] = useState('')
  const [hostsSignal, setHostsSignal] = useState(0)
  const [login, setLogin] = useState<string | null>(null)
  const [owners, setOwners] = useState<CodeOwner[]>([])
  const [owner, setOwner] = useState('')
  const [repos, setRepos] = useState<Repos>({ kind: 'loading' })
  const [filter, setFilter] = useState('')
  const [fullName, setFullName] = useState('')
  const [branch, setBranch] = useState('')
  const [branchTouched, setBranchTouched] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [serverError, setServerError] = useState<string | null>(null)

  useEffect(() => {
    if (!login) return
    let cancelled = false
    fetchGitHubOwners(...(host ? [host] : []))
      .then(list => {
        if (cancelled) return
        const sorted = [...list.filter(o => o.type === 'user'), ...list.filter(o => o.type === 'org')]
        setOwners(sorted)
        setOwner(prev => prev || sorted[0]?.login || login)
      })
      .catch(() => { if (!cancelled) setOwner(prev => prev || login) })
    return () => { cancelled = true }
  }, [login, host])

  useEffect(() => {
    if (!login || !owner) return
    let cancelled = false
    setRepos({ kind: 'loading' })
    listGitHubRepos(...(host ? [owner, host] : [owner]))
      .then(list => { if (!cancelled) setRepos({ kind: 'ready', repos: list }) })
      .catch(err => { if (!cancelled) setRepos({ kind: 'error', message: messageOf(err) }) })
    return () => { cancelled = true }
  }, [login, owner, host])

  const visible = useMemo(() => {
    if (repos.kind !== 'ready') return []
    const q = filter.trim().toLowerCase()
    return q ? repos.repos.filter(r => r.fullName.toLowerCase().includes(q)) : repos.repos
  }, [repos, filter])

  const selectRepo = (repo: CodeGitHubRepo) => {
    setFullName(repo.fullName)
    setBranch(repo.defaultBranch)
    setBranchTouched(false)
    setServerError(null)
  }

  const typed = fullName.trim()
  const match = FULL_NAME.exec(typed)
  const known = repos.kind === 'ready' ? repos.repos.find(r => r.fullName.toLowerCase() === typed.toLowerCase()) : undefined
  const nameError = typed && !match ? 'Use the form owner/name' : null
  const canSubmit = !!login && !!match && !submitting

  const submit = async () => {
    if (!match || submitting) return
    setSubmitting(true)
    setServerError(null)
    const effectiveBranch = (branchTouched ? branch : branch || known?.defaultBranch || '').trim()
    try {
      const project = await importCodeProject({
        owner: match[1],
        name: match[2],
        ...(effectiveBranch ? { branch: effectiveBranch } : {}),
        ...(host ? { host } : {}),
      })
      onChanged?.()
      onNavigate(buildPath('code', { projectId: project.id }))
    } catch (err) {
      setServerError(messageOf(err))
      setSubmitting(false)
    }
  }

  return (
    <div className="h-full min-h-0 overflow-y-auto">
      <div className="mx-auto w-full max-w-2xl space-y-6 px-6 py-8">
        <header className="space-y-1.5">
          <div className="flex items-center gap-2">
            <Download className="size-5 text-primary" aria-hidden />
            <h1 className="text-xl font-semibold tracking-tight text-foreground">Import a repository</h1>
          </div>
          <p className="text-sm text-muted-foreground">
            Bring an existing GitHub repository into Astonish Code as a project with a proven environment.
          </p>
        </header>

        <GitHostPicker
          id="import-host"
          value={host}
          refreshSignal={hostsSignal}
          onChange={h => {
            if (h === host) return
            setHost(h); setLogin(null); setOwners([]); setOwner(''); setRepos({ kind: 'loading' }); setFullName(''); setServerError(null)
          }}
        />

        {host === ADD_GIT_HOST ? (
          <GitHubConnect
            key="new-host"
            newHost
            onConnected={(_l, h) => { setHostsSignal(n => n + 1); setHost(h) }}
          />
        ) : (
          <GitHubConnect
            key={host || 'default'}
            host={host || undefined}
            onConnected={l => setLogin(l)}
            onDisconnected={() => { setLogin(null); setOwners([]); setOwner(''); setRepos({ kind: 'loading' }); setHostsSignal(n => n + 1) }}
          />
        )}

        {login && host !== ADD_GIT_HOST && (
          <form
            className="grid gap-5"
            aria-label="Import settings"
            onSubmit={e => { e.preventDefault(); void submit() }}
          >
            <div className="grid gap-1.5">
              <Label htmlFor="import-owner">Owner</Label>
              <select id="import-owner" value={owner} onChange={e => setOwner(e.target.value)} className={SELECT_CLASS}>
                {owners.length === 0 && <option value={login}>{login}</option>}
                {owners.map(o => (
                  <option key={o.login} value={o.login}>{o.type === 'org' ? `${o.login} (organization)` : o.login}</option>
                ))}
              </select>
            </div>

            <div className="grid gap-2">
              <Label htmlFor="import-filter">Repository</Label>
              <div className="relative">
                <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" aria-hidden />
                <Input
                  id="import-filter"
                  value={filter}
                  onChange={e => setFilter(e.target.value)}
                  placeholder="Filter repositories"
                  className="pl-8"
                  aria-label="Filter repositories"
                />
              </div>
              <div className="max-h-72 overflow-y-auto rounded-xl border border-border">
                {repos.kind === 'loading' && (
                  <div className="space-y-1 p-2" data-testid="import-repos-loading" aria-busy="true">
                    {[0, 1, 2, 3].map(i => (
                      <div key={i} className="flex items-center gap-2 px-2 py-2">
                        <Skeleton className="size-3.5 rounded" />
                        <Skeleton className="h-3.5 flex-1" />
                        <Skeleton className="h-3 w-12" />
                      </div>
                    ))}
                  </div>
                )}
                {repos.kind === 'error' && (
                  <p className="px-3 py-3 text-xs text-muted-foreground" role="status">
                    No repositories found — type owner/name below.
                    <span className="mt-1 block text-destructive">{repos.message}</span>
                  </p>
                )}
                {repos.kind === 'ready' && visible.length === 0 && (
                  <p className="px-3 py-3 text-xs text-muted-foreground" role="status">No repositories found — type owner/name below.</p>
                )}
                {repos.kind === 'ready' && visible.length > 0 && (
                  <ul role="listbox" aria-label="Repositories" className="divide-y divide-[color:var(--border-soft)]">
                    {visible.map(r => {
                      const selected = r.fullName.toLowerCase() === typed.toLowerCase()
                      return (
                        <li key={r.fullName} role="option" aria-selected={selected}>
                          <button
                            type="button"
                            onClick={() => selectRepo(r)}
                            className={cn(
                              'flex w-full items-center gap-2 px-3 py-2 text-left text-sm outline-none hover:bg-[color:var(--item-hover)] focus-visible:bg-[color:var(--item-hover)]',
                              selected && 'bg-[color:var(--item-active)]',
                            )}
                          >
                            <FolderGit2 className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                            <span className="min-w-0 flex-1 truncate text-foreground">{r.fullName}</span>
                            {r.private && (
                              <Badge variant="outline" className="text-muted-foreground"><Lock aria-hidden />private</Badge>
                            )}
                            <span className="shrink-0 font-mono text-[11px] text-muted-foreground">{r.defaultBranch}</span>
                          </button>
                        </li>
                      )
                    })}
                  </ul>
                )}
              </div>
            </div>

            <div className="grid gap-4 sm:grid-cols-[1fr_12rem]">
              <div className="grid gap-1.5">
                <Label htmlFor="import-full-name">owner/name</Label>
                <Input
                  id="import-full-name"
                  value={fullName}
                  onChange={e => { setFullName(e.target.value); setServerError(null) }}
                  placeholder="octo/todo-app"
                  aria-invalid={!!nameError}
                  autoComplete="off"
                />
                {nameError && <p className="text-xs text-destructive">{nameError}</p>}
              </div>
              <div className="grid gap-1.5">
                <Label htmlFor="import-branch">Branch</Label>
                <Input
                  id="import-branch"
                  value={branch}
                  onChange={e => { setBranch(e.target.value); setBranchTouched(true) }}
                  placeholder={known?.defaultBranch || 'default branch'}
                  autoComplete="off"
                />
              </div>
            </div>

            <div className="rounded-xl border border-border bg-muted/40 px-4 py-3 text-sm">
              <p className="font-medium text-foreground">What happens next</p>
              <ol className="mt-1.5 list-decimal space-y-1 pl-5 text-muted-foreground">
                <li>Astonish connects the repository and maps its projects — no build, ready in seconds. Your token stays on the server.</li>
                <li>Open a session to edit, commit and push right away.</li>
                <li>Optional setup steps (environment, preview, checks) run as conversations when you want them.</li>
              </ol>
            </div>

            {serverError && (
              <p className="flex items-start gap-2 text-sm text-destructive" role="alert">
                <AlertCircle className="mt-0.5 size-4 shrink-0" aria-hidden />
                {serverError}
              </p>
            )}

            <div className="flex justify-end">
              <Button type="submit" disabled={!canSubmit}>
                {submitting ? <Loader2 className="animate-spin" aria-hidden /> : <Download aria-hidden />}
                Import
              </Button>
            </div>
          </form>
        )}
      </div>
    </div>
  )
}
