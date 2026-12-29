import { useEffect, useMemo, useState } from 'react'
import { Loader2, RotateCcw } from 'lucide-react'

import { CodeApiError, updateCodeLibraryPack, validateCodeLibraryPack, type CodeLibraryDetail } from '@/api/code'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import PackFlow from './PackFlow'
import PackRulesTab from './PackRulesTab'
import PackTeamTab from './PackTeamTab'
import PackWorkTab from './PackWorkTab'
import { cloneDraft, type PackDraft } from './packDraft'

export interface PackEditorProps {
  detail: CodeLibraryDetail
  /** A save replaced the process (new version and digest). */
  onSaved: (detail: CodeLibraryDetail) => void
  /** Re-fetches the process (after a conflict). */
  onReload: () => void
  /** Reports unsaved changes so navigation can ask first. */
  onDirtyChange?: (dirty: boolean) => void
}

type Tab = 'team' | 'work' | 'rules' | 'playbook' | 'yaml'

/** The editor of one process: header, flow and the Team / Work / Rules / Playbook / YAML tabs. */
export default function PackEditor({ detail, onSaved, onReload, onDirtyChange }: PackEditorProps) {
  const { view } = detail
  const readOnly = !view.editable
  const [draft, setDraft] = useState<PackDraft>(() => cloneDraft(detail.pack))
  const [dirty, setDirty] = useState(false)
  const [tab, setTab] = useState<Tab>('team')
  const [flags, setFlags] = useState<Set<string>>(() => new Set((detail.pack.flags ?? []).map(f => f.id)))
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<{ message: string; conflict?: boolean } | null>(null)
  const [saved, setSaved] = useState<string | null>(null)
  const [yaml, setYaml] = useState(detail.yaml)
  const [yamlDirty, setYamlDirty] = useState(false)
  const [yamlError, setYamlError] = useState<string | null>(null)

  useEffect(() => {
    setDraft(cloneDraft(detail.pack))
    setYaml(detail.yaml)
    setYamlDirty(false)
    setDirty(false)
  }, [detail])
  useEffect(() => { onDirtyChange?.(dirty || yamlDirty) }, [dirty, yamlDirty, onDirtyChange])

  const change = (fn: (d: PackDraft) => void) => {
    if (readOnly) return
    setDraft(prev => { const next = cloneDraft(prev); fn(next); return next })
    setDirty(true)
    setSaved(null)
    setError(null)
  }

  const save = async () => {
    setSaving(true)
    setError(null)
    try {
      const next = await updateCodeLibraryPack(view.id, { pack: draft, digest: view.digest })
      setSaved(`Saved as version ${next.view.version}`)
      onSaved(next)
    } catch (err) {
      const conflict = err instanceof CodeApiError && err.status === 409
      setError({ message: conflict ? 'Changed by someone else.' : err instanceof Error ? err.message : String(err), conflict })
    } finally {
      setSaving(false)
    }
  }

  const applyYaml = async () => {
    setYamlError(null)
    try {
      const v = await validateCodeLibraryPack({ yaml })
      if (!v.ok || !v.pack) { setYamlError(v.error ?? 'Invalid process'); return }
      setDraft({ ...v.pack, id: draft.id, library: draft.library })
      setYaml(v.yaml ?? yaml)
      setYamlDirty(false)
      setDirty(true)
      setSaved(null)
    } catch (err) {
      setYamlError(err instanceof Error ? err.message : String(err))
    }
  }

  const switchTab = (next: string) => {
    if (tab === 'yaml' && yamlDirty && !window.confirm('Discard the YAML changes you did not apply?')) return
    if (tab === 'yaml' && yamlDirty) { setYaml(detail.yaml); setYamlDirty(false) }
    setTab(next as Tab)
  }

  const discard = () => {
    setDraft(cloneDraft(detail.pack))
    setYaml(detail.yaml)
    setYamlDirty(false)
    setDirty(false)
    setError(null)
  }

  const allFlags = draft.flags ?? []
  const available = useMemo(() => view.availableIn.map(p => p.name).join(', '), [view.availableIn])

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="space-y-3 border-b border-border px-6 py-4">
        <div className="flex flex-wrap items-center gap-2">
          <h1 className="text-lg font-semibold tracking-tight text-foreground">{draft.name}</h1>
          <code className="text-xs text-muted-foreground">{view.id}@{view.version}</code>
          {view.builtin ? <Badge variant="outline">built-in · read-only</Badge>
            : readOnly ? <Badge variant="outline">read-only — only the creator or a team admin can edit</Badge>
              : <Badge variant="outline">editable</Badge>}
          {view.forkedFrom && <span className="text-xs text-muted-foreground">forked from {view.forkedFrom}</span>}
        </div>
        <p className="text-xs text-muted-foreground" data-testid="studio-available">
          {view.availableIn.length > 0 ? `Offered by: ${available}` : view.defaultIn.length > 0 ? `Default in ${view.defaultIn.map(p => p.name).join(', ')}` : 'Offered by every project that does not limit its processes.'}
        </p>
        <PackFlow draft={draft} flags={flags} />
        {allFlags.length > 0 && (
          <div className="flex flex-wrap items-center gap-3 text-xs text-muted-foreground">
            <span>Preview with:</span>
            {allFlags.map(f => (
              <label key={f.id} className="inline-flex items-center gap-1.5" title={f.description}>
                <input type="checkbox" checked={flags.has(f.id)} onChange={e => setFlags(prev => { const n = new Set(prev); if (e.target.checked) n.add(f.id); else n.delete(f.id); return n })} />
                {f.id}
              </label>
            ))}
          </div>
        )}
      </div>

      <Tabs value={tab} onValueChange={switchTab} className="min-h-0 flex-1 overflow-y-auto px-6 py-4">
        <TabsList>
          <TabsTrigger value="team">Team</TabsTrigger>
          <TabsTrigger value="work">Work &amp; approvals</TabsTrigger>
          <TabsTrigger value="rules">Rules</TabsTrigger>
          <TabsTrigger value="playbook">Playbook</TabsTrigger>
          <TabsTrigger value="yaml">YAML</TabsTrigger>
        </TabsList>
        <TabsContent value="team"><PackTeamTab draft={draft} onChange={change} readOnly={readOnly} /></TabsContent>
        <TabsContent value="work"><PackWorkTab draft={draft} onChange={change} readOnly={readOnly} /></TabsContent>
        <TabsContent value="rules"><PackRulesTab draft={draft} onChange={change} readOnly={readOnly} onEditYaml={() => switchTab('yaml')} /></TabsContent>
        <TabsContent value="playbook" className="space-y-2">
          <p className="text-xs text-muted-foreground">How the Orchestrator runs the team. {'{{roles}}'}, {'{{kinds}}'} and {'{{rules}}'} are filled in from the process.</p>
          <Textarea aria-label="Playbook" rows={18} className="font-mono text-xs" value={draft.playbook} disabled={readOnly} onChange={e => change(d => { d.playbook = e.target.value })} />
        </TabsContent>
        <TabsContent value="yaml" className="space-y-2">
          <p className="text-xs text-muted-foreground">The whole process as YAML. {dirty ? 'It shows the last saved version; apply replaces your unsaved form changes.' : 'Apply checks it and loads it into the form.'}</p>
          <Textarea aria-label="Process YAML" rows={24} spellCheck={false} className="font-mono text-xs" value={yaml} disabled={readOnly} onChange={e => { setYaml(e.target.value); setYamlDirty(true); setYamlError(null) }} />
          {yamlError && <p role="alert" className="text-xs text-destructive">{yamlError}</p>}
          {!readOnly && <Button size="sm" variant="outline" onClick={() => { void applyYaml() }} disabled={!yamlDirty}>Apply</Button>}
        </TabsContent>
      </Tabs>

      {!readOnly && (
        <div className="flex flex-wrap items-center gap-2 border-t border-border px-6 py-3">
          <Button size="sm" onClick={() => { void save() }} disabled={!dirty || saving}>
            {saving && <Loader2 className="animate-spin" aria-hidden />}
            Save
          </Button>
          <Button size="sm" variant="ghost" onClick={discard} disabled={!dirty || saving}>Discard</Button>
          {dirty && !error && <span className="text-xs text-muted-foreground">Unsaved changes</span>}
          {saved && !dirty && <span role="status" data-testid="studio-saved" className="text-xs text-[color:var(--success)]">{saved}</span>}
          {error && (
            <span role="alert" data-testid="studio-save-error" className="inline-flex items-center gap-2 text-xs text-destructive">
              {error.message}
              {error.conflict && <Button size="sm" variant="outline" onClick={onReload}><RotateCcw aria-hidden /> Reload</Button>}
            </span>
          )}
        </div>
      )}
    </div>
  )
}
