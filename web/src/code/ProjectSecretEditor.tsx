import { useState } from 'react'
import { Loader2, Plus, Trash2, X } from 'lucide-react'

import { CODE_SECRET_FIELDS, type CodeSecretRequirement, type CodeSecretType } from '@/api/code'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import BrowserOnlyNotice from './BrowserOnlyNotice'
import { useCodeHost } from './codeHost'
import { SECRET_TYPE_LABELS } from './secretTypes'

const SELECT_CLASS = 'h-9 rounded-md border border-input bg-transparent px-2 text-sm text-foreground shadow-xs outline-none focus-visible:ring-2 focus-visible:ring-ring/50 disabled:opacity-50'

export interface ProjectSecretEditorProps {
  initial?: CodeSecretRequirement
  /** The web route that manages the declarations, linked on a restricted host. */
  route?: string
  /** Saves the declaration; rejects with the server message to show inline. */
  onSave: (req: CodeSecretRequirement) => Promise<void>
  onCancel: () => void
}

/** Inline editor for one secret declaration (no values). A restricted host
 * (the desktop app) gets a browser notice instead: declarations are
 * browser-only. */
export default function ProjectSecretEditor(props: ProjectSecretEditorProps) {
  const { credentials } = useCodeHost()
  if (!credentials) {
    return <BrowserOnlyNotice inline action="Manage in browser" what="secrets" message="Add, edit and enter secrets in the browser." route={props.route ?? '/code'} />
  }
  return <SecretDeclarationForm {...props} />
}

function SecretDeclarationForm({ initial, onSave, onCancel }: ProjectSecretEditorProps) {
  const [name, setName] = useState(initial?.name ?? '')
  const [type, setType] = useState<CodeSecretType>(initial?.type ?? 'api_key')
  const [description, setDescription] = useState(initial?.description ?? '')
  const [required, setRequired] = useState(initial?.required ?? true)
  const [env, setEnv] = useState(initial?.env ?? [{ var: '', field: CODE_SECRET_FIELDS[initial?.type ?? 'api_key'][0] }])
  const [files, setFiles] = useState(initial?.files ?? [])
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const fields = CODE_SECRET_FIELDS[type]

  const changeType = (t: CodeSecretType) => {
    setType(t)
    const f = CODE_SECRET_FIELDS[t]
    setEnv(rows => rows.map(r => (f.includes(r.field) ? r : { ...r, field: f[0] })))
    setFiles(rows => rows.map(r => (f.includes(r.field) ? r : { ...r, field: f[0] })))
  }

  const save = async () => {
    setSaving(true)
    setError(null)
    try {
      await onSave({
        name: name.trim(), type, description: description.trim() || undefined, required,
        env: env.filter(r => r.var.trim() !== '').map(r => ({ ...r, var: r.var.trim() })),
        files: files.filter(r => r.path.trim() !== '').map(r => ({ ...r, path: r.path.trim(), mode: r.mode?.trim() || undefined })),
      })
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="space-y-2 rounded-lg border border-border px-3 py-3" data-testid="project-secret-editor">
      <div className="grid gap-2 sm:grid-cols-2">
        <Input aria-label="Secret name" placeholder="Name, e.g. sap-aicore" value={name} onChange={e => setName(e.target.value)} disabled={!!initial} />
        <select aria-label="Secret type" className={SELECT_CLASS} value={type} onChange={e => changeType(e.target.value as CodeSecretType)}>
          {(Object.keys(SECRET_TYPE_LABELS) as CodeSecretType[]).map(t => <option key={t} value={t}>{SECRET_TYPE_LABELS[t]}</option>)}
        </select>
      </div>
      <Input aria-label="Description" placeholder="What it is for and where to get it" value={description} onChange={e => setDescription(e.target.value)} />
      <label className="flex items-center gap-2 text-xs text-foreground">
        <input type="checkbox" checked={required} onChange={e => setRequired(e.target.checked)} aria-label="Required" />
        Required — sessions cannot start without it
      </label>

      <div className="space-y-1">
        <p className="text-[11px] font-medium text-muted-foreground">Environment variables</p>
        {env.map((row, i) => (
          <div key={i} className="flex items-center gap-2">
            <Input aria-label={`Variable ${i + 1}`} placeholder="VARIABLE_NAME" className="font-mono" value={row.var} onChange={e => setEnv(rows => rows.map((r, j) => (j === i ? { ...r, var: e.target.value } : r)))} />
            <span className="text-xs text-muted-foreground">←</span>
            <select aria-label={`Variable ${i + 1} field`} className={SELECT_CLASS} value={row.field} onChange={e => setEnv(rows => rows.map((r, j) => (j === i ? { ...r, field: e.target.value } : r)))}>
              {fields.map(f => <option key={f} value={f}>{f}</option>)}
            </select>
            <Button size="sm" variant="ghost" aria-label={`Remove variable ${i + 1}`} onClick={() => setEnv(rows => rows.filter((_, j) => j !== i))}><X aria-hidden /></Button>
          </div>
        ))}
        <Button size="sm" variant="ghost" onClick={() => setEnv(rows => [...rows, { var: '', field: fields[0] }])}><Plus aria-hidden /> Add variable</Button>
      </div>

      <div className="space-y-1">
        <p className="text-[11px] font-medium text-muted-foreground">Files (outside the repository)</p>
        {files.map((row, i) => (
          <div key={i} className="flex items-center gap-2">
            <Input aria-label={`File ${i + 1} path`} placeholder="~/.config/app/creds.json" className="font-mono" value={row.path} onChange={e => setFiles(rows => rows.map((r, j) => (j === i ? { ...r, path: e.target.value } : r)))} />
            <select aria-label={`File ${i + 1} field`} className={SELECT_CLASS} value={row.field} onChange={e => setFiles(rows => rows.map((r, j) => (j === i ? { ...r, field: e.target.value } : r)))}>
              {fields.map(f => <option key={f} value={f}>{f}</option>)}
            </select>
            <Input aria-label={`File ${i + 1} mode`} placeholder="0600" className="w-20 font-mono" value={row.mode ?? ''} onChange={e => setFiles(rows => rows.map((r, j) => (j === i ? { ...r, mode: e.target.value } : r)))} />
            <Button size="sm" variant="ghost" aria-label={`Remove file ${i + 1}`} onClick={() => setFiles(rows => rows.filter((_, j) => j !== i))}><Trash2 aria-hidden /></Button>
          </div>
        ))}
        <Button size="sm" variant="ghost" onClick={() => setFiles(rows => [...rows, { path: '', field: fields[0], mode: '0600' }])}><Plus aria-hidden /> Add file</Button>
      </div>

      {error && <p role="alert" className="text-xs text-destructive" data-testid="project-secret-editor-error">{error}</p>}
      <div className="flex items-center gap-2">
        <Button size="sm" onClick={() => { void save() }} disabled={saving || name.trim() === ''}>
          {saving && <Loader2 className="animate-spin" aria-hidden />}
          Save declaration
        </Button>
        <Button size="sm" variant="ghost" onClick={onCancel} disabled={saving}>Cancel</Button>
      </div>
    </div>
  )
}
