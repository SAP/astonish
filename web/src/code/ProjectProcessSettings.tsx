import { useEffect, useState } from 'react'
import { Loader2 } from 'lucide-react'

import type { CodeProject } from '@/api/code'
import { updateProjectProcess } from '@/api/code'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

export interface ProjectProcessSettingsProps {
  project: CodeProject
  /** Called with the updated project after a successful save. */
  onSaved?: (project: CodeProject) => void
  /** Injectable for tests. */
  save?: (id: string, s: { artifactsBase: string }) => Promise<CodeProject>
}

/** Project page card for Factory settings: the folder agents' documents go to. */
export default function ProjectProcessSettings({ project, onSaved, save = updateProjectProcess }: ProjectProcessSettingsProps) {
  const settings = project.process
  const [folder, setFolder] = useState(settings?.artifactsBase ?? '')
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)

  useEffect(() => {
    setFolder(settings?.artifactsBase ?? '')
  }, [settings?.artifactsBase])

  if (!settings) return null

  const changed = folder.trim() !== settings.artifactsBase
  const preview = (folder.trim().replace(/\\/g, '/').replace(/\/+$/, '') || settings.defaultBase)

  const onSave = async () => {
    setSaving(true)
    setError(null)
    setMessage(null)
    try {
      const updated = await save(project.id, { artifactsBase: folder.trim() })
      setMessage(`Saved. New Factory runs write to ${updated.process?.effectiveBase ?? preview}/.`)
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
          onChange={e => { setFolder(e.target.value); setMessage(null); setError(null) }}
          disabled={saving}
          maxLength={200}
          spellCheck={false}
        />
      </label>
      <p className="text-xs text-muted-foreground" data-testid="project-process-preview">
        Example: <code className="font-mono">{preview}/&lt;feature&gt;/requirements.md</code>
      </p>
      {message && <p role="status" className="text-xs text-[color:var(--success)]">{message}</p>}
      {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
    </section>
  )
}
