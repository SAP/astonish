import { useState, type FormEvent } from 'react'
import { createMarketplace, type MarketplaceDTO, type PluginScope } from '@/api/plugins'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

// Same rules as pkg/api/plugins_handlers.go.
const NAME_RE = /^[a-z0-9][a-z0-9-]{0,62}$/
const REPO_RE = /^[A-Za-z0-9][A-Za-z0-9-]{0,38}\/[A-Za-z0-9._-]{1,100}$/
const REF_RE = /^[A-Za-z0-9._/-]{0,200}$/

interface FormState {
  name: string
  display_name: string
  repo: string
  ref: string
  path: string
}

function validateMarketplaceForm(f: FormState): string | null {
  if (!NAME_RE.test(f.name.trim())) return 'Name must be a lowercase slug (a-z, 0-9, -).'
  if (!REPO_RE.test(f.repo.trim())) return 'Repository must be owner/repo.'
  const ref = f.ref.trim()
  if (!REF_RE.test(ref) || ref.includes('..')) return 'Invalid ref.'
  const path = f.path.trim().replace(/^\/+|\/+$/g, '')
  if (path.startsWith('/') || path.includes('\\')) return 'Path must be relative.'
  if (path.split('/').includes('..')) return 'Path must not contain "..".'
  return null
}

interface AddMarketplaceDialogProps {
  scope: PluginScope
  onClose: () => void
  onCreated: (mp: MarketplaceDTO) => void
}

const FIELDS: { id: keyof FormState; label: string; placeholder: string }[] = [
  { id: 'name', label: 'Name', placeholder: 'acme-plugins' },
  { id: 'display_name', label: 'Display name', placeholder: 'Acme Plugins' },
  { id: 'repo', label: 'GitHub repository', placeholder: 'owner/repo' },
  { id: 'ref', label: 'Ref (optional)', placeholder: 'main' },
  { id: 'path', label: 'Path (optional)', placeholder: 'plugins' },
]

/** Dialog for registering a git-hosted marketplace. */
export default function AddMarketplaceDialog({ scope, onClose, onCreated }: AddMarketplaceDialogProps) {
  const [form, setForm] = useState<FormState>({ name: '', display_name: '', repo: '', ref: '', path: '' })
  const [error, setError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const invalid = validateMarketplaceForm(form)
    if (invalid) {
      setError(invalid)
      return
    }
    setSaving(true)
    setError(null)
    try {
      const mp = await createMarketplace(scope, {
        name: form.name.trim(),
        display_name: form.display_name.trim(),
        repo: form.repo.trim(),
        ref: form.ref.trim(),
        path: form.path.trim().replace(/^\/+|\/+$/g, ''),
      })
      onCreated(mp)
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }

  return (
    <Dialog open onOpenChange={open => { if (!open) onClose() }}>
      <DialogContent>
        <form onSubmit={e => void submit(e)} className="space-y-4">
          <DialogHeader>
            <DialogTitle>Add marketplace</DialogTitle>
            <DialogDescription>
              {scope === 'org'
                ? 'Plugins from this marketplace are offered only inside your organization.'
                : 'Plugins from this marketplace can be offered to every organization.'}
            </DialogDescription>
          </DialogHeader>
          {FIELDS.map(f => (
            <div key={f.id} className="space-y-1">
              <Label htmlFor={`mp-${f.id}`}>{f.label}</Label>
              <Input
                id={`mp-${f.id}`}
                placeholder={f.placeholder}
                value={form[f.id]}
                onChange={e => setForm(prev => ({ ...prev, [f.id]: e.target.value }))}
              />
            </div>
          ))}
          {error && (
            <Alert variant="destructive">
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
            <Button type="submit" disabled={saving}>Add</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
