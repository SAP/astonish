import { useCallback, useEffect, useState } from 'react'
import { Eye, FolderOpen, Loader2, Plus, Trash2 } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { EngineError } from '../localEngine'
import {
  createSkill, deleteSkill, getSkillContent, getSkills, KnownFolder, openKnownFolder, setSkillsEnabled, SkillSource,
  type SkillInfo, type SkillSourceId, type SkillsState,
} from '../localSettings'
import { ConfirmDialog, errorText, NEXT_TURN_NOTE, PaneEmpty, PaneError, PaneLoading } from './paneParts'

const NAME_RE = /^[a-z0-9][a-z0-9_-]{0,63}$/

const GROUPS: Array<{ source: SkillSourceId; label: string }> = [
  { source: SkillSource.Builtin, label: 'Built-in' },
  { source: SkillSource.User, label: 'Yours' },
  { source: SkillSource.Extra, label: 'Extra folders' },
]

export interface SkillsPaneProps {
  onConfigChanged: () => void
}

/** Settings → Skills: built-in and your skills, shared with astonish code. */
export default function SkillsPane({ onConfigChanged }: SkillsPaneProps) {
  const [state, setState] = useState<SkillsState | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [creating, setCreating] = useState(false)
  const [created, setCreated] = useState<string | null>(null)
  const [viewing, setViewing] = useState<{ name: string; content: string | null; error?: string } | null>(null)
  const [confirm, setConfirm] = useState<SkillInfo | null>(null)
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState<string | null>(null)

  const load = useCallback(async () => {
    setError(null)
    try {
      setState(await getSkills())
    } catch (err) {
      setError(errorText(err))
    }
  }, [])
  useEffect(() => { void load() }, [load])

  const toggle = async (on: boolean) => {
    setActionError(null)
    setState(s => (s ? { ...s, enabled: on } : s))
    try {
      await setSkillsEnabled(on)
      onConfigChanged()
    } catch (err) {
      setState(s => (s ? { ...s, enabled: !on } : s))
      setActionError(errorText(err))
    }
  }

  const view = async (name: string) => {
    setViewing({ name, content: null })
    try {
      const content = await getSkillContent(name)
      setViewing(v => (v?.name === name ? { name, content } : v))
    } catch (err) {
      setViewing(v => (v?.name === name ? { name, content: null, error: errorText(err) } : v))
    }
  }

  const openFolder = async () => {
    setActionError(null)
    try {
      await openKnownFolder(KnownFolder.Skills)
    } catch (err) {
      setActionError(errorText(err))
    }
  }

  const remove = async () => {
    if (!confirm) return
    setDeleting(true)
    setDeleteError(null)
    try {
      await deleteSkill(confirm.name)
      setConfirm(null)
      onConfigChanged()
      await load()
    } catch (err) {
      setDeleteError(errorText(err))
    } finally {
      setDeleting(false)
    }
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center gap-2">
        <h2 className="text-lg font-semibold text-foreground">Skills</h2>
        <div className="flex-1" />
        <Button size="sm" variant="outline" onClick={() => { void openFolder() }}><FolderOpen className="size-4" aria-hidden /> Open skills folder</Button>
        <Button size="sm" onClick={() => { setCreated(null); setCreating(true) }}><Plus className="size-4" aria-hidden /> New skill</Button>
      </div>
      {error && <PaneError message={error} onRetry={() => { void load() }} />}
      {!state && !error && <PaneLoading />}
      {actionError && <PaneError message={actionError} />}
      {created && <p role="status" className="text-xs text-[color:var(--success)]">Created at <span className="font-mono">{created}</span></p>}
      {state && (
        <>
          <label className="flex items-center gap-3 rounded-xl border border-border bg-card p-3 text-sm">
            <Switch aria-label="Skills enabled" checked={state.enabled} onCheckedChange={v => { void toggle(v) }} />
            <span className="text-foreground">Skills enabled</span>
          </label>
          {state.skills.length === 0 && <PaneEmpty>No skills yet.</PaneEmpty>}
          {GROUPS.map(g => {
            const list = state.skills.filter(s => s.source === g.source)
            if (list.length === 0) return null
            return (
              <section key={g.source} className="space-y-2">
                <h3 className="text-sm font-medium text-foreground">{g.label}</h3>
                <ul className="space-y-2">
                  {list.map(s => (
                    <li key={s.name} aria-label={`Skill ${s.name}`} className="space-y-1 rounded-xl border border-border bg-card p-3">
                      <div className="flex items-center gap-2">
                        <span className="font-mono text-sm text-foreground">{s.name}</span>
                        <div className="flex-1" />
                        <Button size="sm" variant="ghost" aria-label={`View ${s.name}`} onClick={() => { void view(s.name) }}><Eye className="size-3.5" aria-hidden /> View</Button>
                        {s.source === SkillSource.User && (
                          <Button size="sm" variant="ghost" aria-label={`Delete ${s.name}`} onClick={() => { setDeleteError(null); setConfirm(s) }}><Trash2 className="size-3.5" aria-hidden /> Delete</Button>
                        )}
                      </div>
                      {s.description && <p className="text-xs text-muted-foreground">{s.description}</p>}
                      {s.missing.length > 0 && <p className="text-xs text-[color:var(--warning,#b45309)]">Missing: {s.missing.join(', ')}</p>}
                    </li>
                  ))}
                </ul>
              </section>
            )
          })}
          <p className="text-xs text-muted-foreground">Your skills live in <span className="font-mono">{state.userDir}</span>. {NEXT_TURN_NOTE}</p>
        </>
      )}
      {creating && (
        <NewSkillDialog onClose={() => setCreating(false)} onCreated={path => {
          setCreating(false)
          setCreated(path)
          onConfigChanged()
          void load()
        }} />
      )}
      <Dialog open={!!viewing} onOpenChange={o => { if (!o) setViewing(null) }}>
        <DialogContent className="max-w-2xl">
          <DialogHeader>
            <DialogTitle>{viewing?.name}</DialogTitle>
            <DialogDescription>SKILL.md</DialogDescription>
          </DialogHeader>
          {viewing?.error && <PaneError message={viewing.error} />}
          {viewing && viewing.content === null && !viewing.error && <Loader2 className="size-4 animate-spin" aria-label="Loading" />}
          {viewing?.content != null && <pre className="max-h-[60vh] overflow-auto whitespace-pre-wrap rounded-lg bg-muted p-3 font-mono text-xs">{viewing.content}</pre>}
        </DialogContent>
      </Dialog>
      <ConfirmDialog open={!!confirm} title={`Delete ${confirm?.name ?? ''}?`} description="The skill folder is removed from this Mac."
        confirmLabel="Delete" busy={deleting} error={deleteError} onConfirm={() => { void remove() }} onCancel={() => setConfirm(null)} />
    </div>
  )
}

function NewSkillDialog({ onClose, onCreated }: { onClose: () => void; onCreated: (path: string) => void }) {
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const valid = NAME_RE.test(name)
  const save = async () => {
    setSaving(true)
    setError(null)
    try {
      onCreated(await createSkill(name, description))
    } catch (err) {
      setError(err instanceof EngineError && err.status === 409 ? 'A skill with this name already exists' : errorText(err))
    } finally {
      setSaving(false)
    }
  }
  return (
    <Dialog open onOpenChange={o => { if (!o && !saving) onClose() }}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>New skill</DialogTitle>
          <DialogDescription>Creates a SKILL.md in your skills folder for you to edit.</DialogDescription>
        </DialogHeader>
        <form className="space-y-3" onSubmit={e => { e.preventDefault(); if (valid && !saving) void save() }}>
          <div className="space-y-1">
            <Label htmlFor="skill-name">Name</Label>
            <Input id="skill-name" value={name} onChange={e => setName(e.target.value)} placeholder="my-skill" className="h-8 font-mono text-xs" />
            {name !== '' && !valid && <p className="text-[11px] text-destructive">Use lowercase letters, digits, dashes or underscores.</p>}
          </div>
          <div className="space-y-1">
            <Label htmlFor="skill-description">Description</Label>
            <Input id="skill-description" value={description} onChange={e => setDescription(e.target.value)} placeholder="When the agent should use this skill" className="h-8 text-xs" />
          </div>
          {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={saving}>Cancel</Button>
            <Button type="submit" disabled={!valid || saving}>{saving && <Loader2 className="size-3.5 animate-spin" aria-hidden />} Create</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
