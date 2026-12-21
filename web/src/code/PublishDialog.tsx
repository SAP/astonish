import { useEffect, useState } from 'react'
import { AlertCircle, Loader2 } from 'lucide-react'

import { fetchGitHubOwners, publishCodeSession, type CodeOwner, type CodeProject, type CodeSession } from '@/api/code'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import GitHostPicker, { ADD_GIT_HOST } from './GitHostPicker'
import GitHubConnect from './GitHubConnect'
import { repoNameError, slugifyRepoName } from './projectFormat'

export interface PublishDialogProps {
  session: CodeSession
  open: boolean
  onOpenChange: (open: boolean) => void
  onPublished: (project: CodeProject) => void
}

type Visibility = 'private' | 'public'

/** Publish a standalone session as a GitHub repository + Astonish Project. */
export default function PublishDialog({ session, open, onOpenChange, onPublished }: PublishDialogProps) {
  const [host, setHost] = useState('')
  const [hostsSignal, setHostsSignal] = useState(0)
  const [login, setLogin] = useState<string | null>(null)
  const [owners, setOwners] = useState<CodeOwner[]>([])
  const [ownersError, setOwnersError] = useState<string | null>(null)
  const [owner, setOwner] = useState('')
  const [name, setName] = useState(() => slugifyRepoName(session.title))
  const [touched, setTouched] = useState(false)
  const [visibility, setVisibility] = useState<Visibility>('private')
  const [submitting, setSubmitting] = useState(false)
  const [serverError, setServerError] = useState<string | null>(null)

  useEffect(() => {
    if (!open) return
    setName(slugifyRepoName(session.title))
    setTouched(false)
    setServerError(null)
  }, [open, session.title])

  useEffect(() => {
    if (!login) return
    let cancelled = false
    fetchGitHubOwners(...(host ? [host] : []))
      .then(list => {
        if (cancelled) return
        const sorted = [...list.filter(o => o.type === 'user'), ...list.filter(o => o.type === 'org')]
        setOwners(sorted)
        setOwner(prev => prev || sorted[0]?.login || login)
        setOwnersError(null)
      })
      .catch(err => { if (!cancelled) setOwnersError(err instanceof Error ? err.message : String(err)) })
    return () => { cancelled = true }
  }, [login, host])

  const nameError = repoNameError(name)
  const selectedOwner = owners.find(o => o.login === owner)
  const canSubmit = !!login && !!owner && !nameError && !submitting

  const submit = async () => {
    setTouched(true)
    if (!canSubmit) return
    setSubmitting(true)
    setServerError(null)
    try {
      const project = await publishCodeSession(session.id, {
        owner,
        ownerType: selectedOwner?.type ?? 'user',
        name,
        private: visibility === 'private',
        ...(host ? { host } : {}),
      })
      onPublished(project)
      onOpenChange(false)
    } catch (err) {
      setServerError(err instanceof Error ? err.message : String(err))
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={next => { if (!submitting) onOpenChange(next) }}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Publish to GitHub</DialogTitle>
          <DialogDescription>Create a repository and an Astonish project from this session.</DialogDescription>
        </DialogHeader>

        <GitHostPicker
          id="publish-host"
          value={host}
          refreshSignal={hostsSignal}
          onChange={h => { if (h !== host) { setHost(h); setLogin(null); setOwners([]); setOwner(''); setServerError(null) } }}
        />

        {host === ADD_GIT_HOST ? (
          <GitHubConnect key="new-host" newHost onConnected={(_l, h) => { setHostsSignal(n => n + 1); setHost(h) }} />
        ) : (
          <GitHubConnect
            key={host || 'default'}
            host={host || undefined}
            onConnected={l => setLogin(l)}
            onDisconnected={() => { setLogin(null); setOwners([]); setOwner(''); setHostsSignal(n => n + 1) }}
          />
        )}

        {login && host !== ADD_GIT_HOST && (
          <form
            className="grid gap-4"
            onSubmit={e => { e.preventDefault(); void submit() }}
            aria-label="Publish settings"
          >
            <div className="grid gap-1.5">
              <Label htmlFor="publish-owner">Owner</Label>
              <div className="flex items-center gap-2">
                {selectedOwner?.avatarUrl && <img src={selectedOwner.avatarUrl} alt="" className="size-6 rounded-full" />}
                <select
                  id="publish-owner"
                  value={owner}
                  onChange={e => setOwner(e.target.value)}
                  className="h-9 w-full rounded-md border border-input bg-transparent px-3 text-sm text-foreground shadow-xs outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
                >
                  {owners.length === 0 && <option value={login}>{login}</option>}
                  {owners.map(o => (
                    <option key={o.login} value={o.login}>{o.type === 'org' ? `${o.login} (organization)` : o.login}</option>
                  ))}
                </select>
              </div>
              {ownersError && <p className="text-xs text-destructive">{ownersError}</p>}
            </div>

            <div className="grid gap-1.5">
              <Label htmlFor="publish-name">Repository name</Label>
              <Input
                id="publish-name"
                value={name}
                onChange={e => { setName(e.target.value); setTouched(true) }}
                aria-invalid={touched && !!nameError}
                aria-describedby={touched && nameError ? 'publish-name-error' : undefined}
              />
              {touched && nameError && <p id="publish-name-error" className="text-xs text-destructive">{nameError}</p>}
            </div>

            <div className="grid gap-1.5">
              <Label>Visibility</Label>
              <RadioGroup value={visibility} onValueChange={v => setVisibility(v as Visibility)} className="flex gap-4" aria-label="Visibility">
                <label className="inline-flex items-center gap-2 text-sm text-foreground">
                  <RadioGroupItem value="private" aria-label="Private" /> Private
                </label>
                <label className="inline-flex items-center gap-2 text-sm text-foreground">
                  <RadioGroupItem value="public" aria-label="Public" /> Public
                </label>
              </RadioGroup>
            </div>

            <p className="rounded-lg bg-muted/60 px-3 py-2 text-xs leading-relaxed text-muted-foreground">
              Your workspace is committed and pushed to main. Astonish then rebuilds the environment in a clean container and saves it as Env v1.
            </p>

            {serverError && (
              <p role="alert" className="flex items-start gap-2 text-sm text-destructive">
                <AlertCircle className="mt-0.5 size-4 shrink-0" aria-hidden />
                {serverError}
              </p>
            )}

            <DialogFooter>
              <Button type="button" variant="ghost" onClick={() => onOpenChange(false)} disabled={submitting}>Cancel</Button>
              <Button type="submit" disabled={!canSubmit}>
                {submitting && <Loader2 className="animate-spin" aria-hidden />}
                Publish
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}
