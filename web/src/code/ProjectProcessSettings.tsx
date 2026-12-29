import { useCallback, useEffect, useState } from 'react'
import { Loader2, RotateCcw } from 'lucide-react'

import type { CodeProcessPackInfo, CodeProject, CodeProjectProcessUpdate } from '@/api/code'
import { listCodeProcessPacks, updateProjectProcess } from '@/api/code'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { buildPath } from '@/hooks/useHashRouter'

export interface ProjectProcessSettingsProps {
  project: CodeProject
  /** Called with the updated project after a successful save. */
  onSaved?: (project: CodeProject) => void
  /** Opens Process Studio on a process; the link is hidden when absent. */
  onNavigate?: (path: string) => void
  /** Injectable for tests. */
  save?: (id: string, s: CodeProjectProcessUpdate) => Promise<CodeProject>
  /** Injectable for tests. */
  loadPacks?: () => Promise<CodeProcessPackInfo[]>
}

const BUILTIN_DEFAULT = 'software-dev'
const defaultLoadPacks = async () => (await listCodeProcessPacks()).packs

function sameList(a: string[], b: string[]): boolean {
  return a.length === b.length && a.every((x, i) => x === b[i])
}

/** Project page card for Factory settings: the documents folder and the processes the project offers. */
export default function ProjectProcessSettings({ project, onSaved, onNavigate, save = updateProjectProcess, loadPacks = defaultLoadPacks }: ProjectProcessSettingsProps) {
  const settings = project.process
  const savedIDs = settings?.packIds ?? []
  const savedDefault = settings?.packId ?? ''
  const [folder, setFolder] = useState(settings?.artifactsBase ?? '')
  const [packIDs, setPackIDs] = useState<string[]>(savedIDs)
  const [defaultID, setDefaultID] = useState(savedDefault)
  const [packs, setPacks] = useState<CodeProcessPackInfo[] | null>(null)
  const [packsError, setPacksError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)

  const fetchPacks = useCallback(() => {
    setPacksError(null)
    loadPacks().then(setPacks).catch(err => setPacksError(err instanceof Error ? err.message : String(err)))
  }, [loadPacks])
  useEffect(() => { fetchPacks() }, [fetchPacks])

  useEffect(() => {
    setFolder(settings?.artifactsBase ?? '')
  }, [settings?.artifactsBase])
  const savedKey = savedIDs.join(',')
  useEffect(() => {
    setPackIDs(savedKey ? savedKey.split(',') : [])
    setDefaultID(savedDefault)
  }, [savedKey, savedDefault])

  if (!settings) return null

  const all = packIDs.length === 0
  const effectiveDefault = defaultID || (all || packIDs.includes(BUILTIN_DEFAULT) ? BUILTIN_DEFAULT : packIDs[0])
  const folderChanged = folder.trim() !== settings.artifactsBase
  const processChanged = !sameList(packIDs, savedIDs) || defaultID !== savedDefault
  const changed = folderChanged || processChanged
  const preview = (folder.trim().replace(/\\/g, '/').replace(/\/+$/, '') || settings.defaultBase)
  const offered = (packs ?? []).filter(p => all || packIDs.includes(p.id))
  const nameOf = (id: string) => packs?.find(p => p.id === id)?.name ?? id

  const reset = () => { setMessage(null); setError(null) }
  const toggle = (id: string, on: boolean) => {
    reset()
    const base = all ? (packs ?? []).map(p => p.id) : packIDs
    const next = on ? [...base.filter(x => x !== id), id] : base.filter(x => x !== id)
    setPackIDs(next)
    if (!on && defaultID === id) setDefaultID('')
  }
  const setAll = (on: boolean) => {
    reset()
    if (on) setPackIDs([])
    else setPackIDs([effectiveDefault])
  }

  const onSave = async () => {
    setSaving(true)
    reset()
    try {
      const body: CodeProjectProcessUpdate = {}
      if (folderChanged) body.artifactsBase = folder.trim()
      if (processChanged) {
        body.packIds = packIDs
        // A default the list no longer offers falls back to the first offered process.
        body.packId = !all && !packIDs.includes(effectiveDefault) ? packIDs[0] : defaultID
      }
      const updated = await save(project.id, body)
      setMessage(`Saved. New Factory runs write to ${updated.process?.effectiveBase ?? preview}/ and use ${nameOf(updated.process?.effectivePackId || effectiveDefault)} by default.`)
      onSaved?.(updated)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }

  return (
    <section className="space-y-3 rounded-xl border border-border px-4 py-3" aria-labelledby="project-process-heading" data-testid="project-process-settings">
      <div className="flex items-center justify-between gap-2">
        <h2 id="project-process-heading" className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Factory</h2>
        <Button size="sm" variant="outline" onClick={() => { void onSave() }} disabled={!changed || saving}>
          {saving && <Loader2 className="animate-spin" aria-hidden />}
          Save
        </Button>
      </div>
      <p className="text-xs text-muted-foreground">
        Folder in this repository where the agents save the documents of a Factory run (requirements, architecture, UX design, QA report). Each run uses its own subfolder. Changes apply to runs started later.
      </p>
      <label className="block space-y-1 text-xs text-muted-foreground">
        <span>Documents folder</span>
        <Input
          aria-label="Documents folder"
          value={folder}
          placeholder={settings.defaultBase}
          onChange={e => { setFolder(e.target.value); reset() }}
          disabled={saving}
          maxLength={200}
          spellCheck={false}
        />
      </label>
      <p className="text-xs text-muted-foreground" data-testid="project-process-preview">
        Example: <code className="font-mono">{preview}/&lt;feature&gt;/requirements.md</code>
      </p>

      <fieldset className="space-y-2" data-testid="project-processes">
        <legend className="text-xs font-medium text-foreground">Processes</legend>
        {packs === null && !packsError && (
          <p className="inline-flex items-center gap-1.5 text-xs text-muted-foreground"><Loader2 className="size-3.5 animate-spin" aria-hidden /> Loading processes…</p>
        )}
        {packsError && (
          <p role="alert" className="flex items-center gap-2 text-xs text-destructive">
            Couldn't load processes
            <Button size="sm" variant="ghost" onClick={fetchPacks}><RotateCcw aria-hidden /> Retry</Button>
          </p>
        )}
        {packs && (
          <>
            <label className="inline-flex items-center gap-1.5 text-xs text-foreground">
              <input type="checkbox" aria-label="Offer all processes" checked={all} disabled={saving} onChange={e => setAll(e.target.checked)} />
              Offer all processes
            </label>
            <div className="flex flex-wrap gap-x-4 gap-y-1.5 text-xs text-foreground">
              {packs.map(p => {
                const checked = all || packIDs.includes(p.id)
                return (
                  <label key={p.id} className="inline-flex items-center gap-1.5" title={p.id === effectiveDefault ? 'The default process is always offered' : p.description}>
                    <input
                      type="checkbox"
                      aria-label={`Offer ${p.name}`}
                      checked={checked}
                      disabled={saving || all || p.id === effectiveDefault}
                      onChange={e => toggle(p.id, e.target.checked)}
                    />
                    {p.name}
                  </label>
                )
              })}
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <label className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
                Default
                <select
                  aria-label="Default process"
                  value={effectiveDefault}
                  disabled={saving}
                  onChange={e => { reset(); setDefaultID(e.target.value === BUILTIN_DEFAULT ? '' : e.target.value) }}
                  className="h-7 rounded-md border border-[color:var(--border-soft)] bg-background px-1.5 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
                >
                  {offered.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
                </select>
              </label>
              {onNavigate && (
                <button type="button" className="text-xs text-primary hover:underline" onClick={() => onNavigate(buildPath('code', { subView: 'processes', subKey: effectiveDefault }))}>
                  Edit in Process Studio
                </button>
              )}
            </div>
          </>
        )}
      </fieldset>
      {message && <p role="status" className="text-xs text-[color:var(--success)]">{message}</p>}
      {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
    </section>
  )
}
