import { useEffect, useState } from 'react'
import { Loader2 } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { FIELD, ID_RE } from './packDraft'

export interface ProcessCreateRequest {
  id: string
  name: string
  description: string
  /** Import: the YAML of the process (absent = fork). */
  yaml?: string
}

export interface ProcessCreateDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** Fork: the process being copied; absent = import YAML. */
  from?: { id: string; name: string }
  onCreate: (req: ProcessCreateRequest) => Promise<void>
}

/** Fork a process or import one from YAML under a new id. */
export default function ProcessCreateDialog({ open, onOpenChange, from, onCreate }: ProcessCreateDialogProps) {
  const [id, setID] = useState('')
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [yaml, setYaml] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    if (!open) return
    setID(from ? `${from.id}-copy`.slice(0, 40) : '')
    setName(from ? `${from.name} (copy)` : '')
    setDescription('')
    setYaml('')
    setError(null)
  }, [open, from])

  const idValid = ID_RE.test(id)
  const canCreate = idValid && !busy && (from ? true : yaml.trim() !== '')

  const submit = async () => {
    setBusy(true)
    setError(null)
    try {
      await onCreate({ id, name: name.trim(), description: description.trim(), ...(from ? {} : { yaml }) })
      onOpenChange(false)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{from ? `Fork ${from.name}` : 'Import a process'}</DialogTitle>
          <DialogDescription>
            {from ? 'A one-time copy for your team, starting at version 1.0.0. Later changes to the original do not reach it.' : 'Paste a process YAML (for example one exported from another team).'}
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3">
          <label className={FIELD}>
            <span>Id</span>
            <Input aria-label="Process id" value={id} onChange={e => setID(e.target.value)} aria-invalid={id !== '' && !idValid} />
            {id !== '' && !idValid && <span className="text-destructive">Lowercase letters, digits, - and _ (at most 40).</span>}
          </label>
          <label className={FIELD}>
            <span>Name</span>
            <Input aria-label="Process name" value={name} onChange={e => setName(e.target.value)} />
          </label>
          <label className={FIELD}>
            <span>Description</span>
            <Input aria-label="Process description" value={description} onChange={e => setDescription(e.target.value)} />
          </label>
          {!from && (
            <label className={FIELD}>
              <span>YAML</span>
              <Textarea aria-label="Process YAML to import" rows={10} className="font-mono text-xs" value={yaml} onChange={e => setYaml(e.target.value)} />
              <input
                type="file"
                accept=".yaml,.yml,text/yaml"
                aria-label="YAML file"
                className="text-xs"
                onChange={e => { const f = e.target.files?.[0]; if (f) void f.text().then(setYaml) }}
              />
            </label>
          )}
          {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        </div>
        <DialogFooter>
          <Button variant="ghost" onClick={() => onOpenChange(false)} disabled={busy}>Cancel</Button>
          <Button onClick={() => { void submit() }} disabled={!canCreate}>
            {busy && <Loader2 className="animate-spin" aria-hidden />}
            {from ? 'Fork' : 'Import'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
