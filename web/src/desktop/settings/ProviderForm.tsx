import { useEffect, useMemo, useState } from 'react'
import { CheckCircle2, Loader2, XCircle } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { cn } from '@/lib/utils'
import { EngineError } from '../localEngine'
import {
  createProvider, deviceAuthKindFor, ProviderAuth, testProvider, updateProvider,
  type ProviderEntry, type ProviderTestResult, type ProviderType,
} from '../localSettings'
import DeviceCodeSignIn from './DeviceCodeSignIn'

export const PROVIDER_NAME_RE = /^[A-Za-z0-9 ._-]{1,64}$/
export const NAME_HELP = 'Use 1–64 letters, digits, spaces, dots, dashes or underscores.'
export const EXISTS_TEXT = 'A provider with this name already exists'
export const STORED_PLACEHOLDER = 'Stored — leave blank to keep'

export function validProviderName(name: string): boolean {
  return PROVIDER_NAME_RE.test(name) && name.trim() === name
}

/** Error text for a failed save. */
export function saveErrorText(err: unknown): string {
  if (err instanceof EngineError && err.status === 409) return EXISTS_TEXT
  return err instanceof Error ? err.message : String(err)
}

/** Initial field values: defaults for a new provider, non-secret values for an edit. */
export function initialValues(type: ProviderType, entry?: ProviderEntry): Record<string, string> {
  const out: Record<string, string> = {}
  for (const f of type.fields) {
    if (f.secret) out[f.key] = ''
    else out[f.key] = entry?.fields[f.key] ?? f.default ?? ''
  }
  return out
}

export interface ProviderTypePickerProps {
  types: ProviderType[]
  onPick: (type: ProviderType) => void
}

/** Provider type cards: recommended first, the rest behind "Show all providers". */
export function ProviderTypePicker({ types, onPick }: ProviderTypePickerProps) {
  const [all, setAll] = useState(false)
  const recommended = types.filter(t => t.recommended)
  const shown = all || recommended.length === 0 ? types : recommended
  return (
    <div className="space-y-3">
      <div className="grid grid-cols-2 gap-2">
        {shown.map(t => (
          <button key={t.id} type="button" onClick={() => onPick(t)}
            className="rounded-xl border border-border bg-card px-3 py-3 text-left text-sm font-medium text-foreground transition hover:border-primary/50 hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring/50 outline-none">
            {t.displayName}
            <span className="mt-0.5 block text-[11px] font-normal text-muted-foreground">
              {t.auth === ProviderAuth.DeviceCode ? 'Sign in' : t.auth === ProviderAuth.None ? 'Runs locally, no key' : 'API key'}
            </span>
          </button>
        ))}
      </div>
      {!all && recommended.length > 0 && recommended.length < types.length && (
        <Button variant="ghost" size="sm" onClick={() => setAll(true)}>Show all providers</Button>
      )}
    </div>
  )
}

export interface ProviderFieldsProps {
  type: ProviderType
  mode: 'create' | 'edit'
  name: string
  onNameChange?: (name: string) => void
  values: Record<string, string>
  onChange: (values: Record<string, string>) => void
  secretsSet?: Record<string, boolean>
  disabled?: boolean
}

/** The inputs of one provider type. Secret fields are password inputs and never prefilled. */
export function ProviderFields({ type, mode, name, onNameChange, values, onChange, secretsSet = {}, disabled }: ProviderFieldsProps) {
  const nameInvalid = mode === 'create' && name !== '' && !validProviderName(name)
  return (
    <div className="space-y-3">
      {mode === 'create' && (
        <div className="space-y-1">
          <Label htmlFor="provider-name">Name</Label>
          <Input id="provider-name" value={name} disabled={disabled} onChange={e => onNameChange?.(e.target.value)} aria-invalid={nameInvalid} />
          {nameInvalid && <p className="text-[11px] text-destructive">{NAME_HELP}</p>}
        </div>
      )}
      {type.fields.map(f => {
        const id = `provider-field-${f.key}`
        return (
          <div key={f.key} className="space-y-1">
            <Label htmlFor={id}>{f.label}{f.optional && <span className="text-muted-foreground"> (optional)</span>}</Label>
            <Input
              id={id}
              type={f.secret ? 'password' : 'text'}
              autoComplete="off"
              value={values[f.key] ?? ''}
              disabled={disabled}
              placeholder={f.secret && mode === 'edit' && secretsSet[f.key] ? STORED_PLACEHOLDER : f.default}
              onChange={e => onChange({ ...values, [f.key]: e.target.value })}
            />
          </div>
        )
      })}
    </div>
  )
}

/** Whether the required fields are filled (a stored secret counts in edit). */
export function fieldsComplete(type: ProviderType, values: Record<string, string>, mode: 'create' | 'edit', secretsSet: Record<string, boolean> = {}): boolean {
  return type.fields.every(f => f.optional || (values[f.key] ?? '').trim() !== '' || (mode === 'edit' && f.secret && secretsSet[f.key]))
}

export function TestResult({ result }: { result: ProviderTestResult | null }) {
  if (!result) return null
  return (
    <p role="status" className={cn('flex items-center gap-1.5 text-xs', result.ok ? 'text-[color:var(--success)]' : 'text-destructive')}>
      {result.ok ? <CheckCircle2 className="size-3.5" aria-hidden /> : <XCircle className="size-3.5" aria-hidden />} {result.message}
    </p>
  )
}

export interface ProviderFormProps {
  open: boolean
  mode: 'create' | 'edit'
  types: ProviderType[]
  /** The provider being edited. */
  entry?: ProviderEntry
  onClose: () => void
  onSaved: (name: string) => void
}

/** Add or edit a provider (dialog). */
export default function ProviderForm({ open, mode, types, entry, onClose, onSaved }: ProviderFormProps) {
  const editType = useMemo(() => (entry ? types.find(t => t.id === entry.type) ?? null : null), [entry, types])
  const [type, setType] = useState<ProviderType | null>(editType)
  const [name, setName] = useState('')
  const [values, setValues] = useState<Record<string, string>>({})
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState(false)
  const [result, setResult] = useState<ProviderTestResult | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    if (!open) return
    setType(editType)
    setName(entry?.name ?? '')
    setValues(editType ? initialValues(editType, entry) : {})
    setResult(null)
    setError(null)
  }, [open, editType, entry])

  const pick = (t: ProviderType) => {
    setType(t)
    setName(t.id)
    setValues(initialValues(t))
  }

  const secretsSet = entry?.secretsSet ?? {}
  const canSave = !!type && !saving && fieldsComplete(type, values, mode, secretsSet) && (mode === 'edit' || validProviderName(name))

  const save = async () => {
    if (!type) return
    setSaving(true)
    setError(null)
    try {
      if (mode === 'create') await createProvider(name, type.id, values)
      else await updateProvider(entry!.name, values)
      onSaved(mode === 'create' ? name : entry!.name)
    } catch (err) {
      setError(saveErrorText(err))
    } finally {
      setSaving(false)
    }
  }

  const test = async () => {
    if (!type) return
    setTesting(true)
    setResult(null)
    try {
      setResult(await testProvider({ name: entry?.name ?? '', type: type.id, fields: values }))
    } catch (err) {
      setResult({ ok: false, message: err instanceof Error ? err.message : String(err) })
    } finally {
      setTesting(false)
    }
  }

  const device = type ? deviceAuthKindFor(type.id) : null
  return (
    <Dialog open={open} onOpenChange={o => { if (!o && !saving) onClose() }}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{mode === 'create' ? (type ? `Add ${type.displayName}` : 'Add provider') : `Edit ${entry?.name}`}</DialogTitle>
          <DialogDescription>Saved in your Astonish config on this Mac, shared with astonish code. Keys are never shown again.</DialogDescription>
        </DialogHeader>
        {!type ? (
          <ProviderTypePicker types={types} onPick={pick} />
        ) : device && mode === 'create' ? (
          <div className="space-y-3">
            <ProviderFields type={{ ...type, fields: [] }} mode="create" name={name} onNameChange={setName} values={values} onChange={setValues} />
            {validProviderName(name) && <DeviceCodeSignIn key={name} kind={device} name={name} onDone={onSaved} />}
          </div>
        ) : (
          <div className="space-y-3">
            <ProviderFields type={type} mode={mode} name={name} onNameChange={setName} values={values} onChange={setValues} secretsSet={secretsSet} disabled={saving} />
            <TestResult result={result} />
            {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
          </div>
        )}
        {type && !(device && mode === 'create') && (
          <DialogFooter>
            <Button variant="ghost" onClick={onClose} disabled={saving}>Cancel</Button>
            <Button variant="outline" onClick={() => { void test() }} disabled={testing || saving}>
              {testing && <Loader2 className="size-4 animate-spin" aria-hidden />} Test connection
            </Button>
            <Button onClick={() => { void save() }} disabled={!canSave}>
              {saving && <Loader2 className="size-4 animate-spin" aria-hidden />} Save
            </Button>
          </DialogFooter>
        )}
      </DialogContent>
    </Dialog>
  )
}
