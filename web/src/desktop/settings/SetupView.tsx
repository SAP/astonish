import { useCallback, useEffect, useMemo, useState } from 'react'
import { ArrowLeft, CheckCircle2, FolderPlus, Loader2, RotateCcw, Search, Sparkles } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { cn } from '@/lib/utils'
import {
  createProvider, deviceAuthKindFor, listProviderModels, listProviders, providerTypes, setDefaultModel, testProvider, updateProvider,
  type LocalModel, type ProviderEntry, type ProviderTestResult, type ProviderType,
} from '../localSettings'
import DeviceCodeSignIn from './DeviceCodeSignIn'
import { fieldsComplete, initialValues, ProviderFields, ProviderTypePicker, saveErrorText, TestResult, validProviderName } from './ProviderForm'

export const SetupStep = {
  Welcome: 'welcome',
  Provider: 'provider',
  Connect: 'connect',
  Model: 'model',
  Done: 'done',
} as const
export type SetupStepId = typeof SetupStep[keyof typeof SetupStep]

export interface SetupViewProps {
  /** "Set up later": back to the app without a model. */
  onDefer: () => void
  /** Setup finished (a default model is set). */
  onFinish: () => void
  onAdd: () => void
}

function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/** Full-screen first-run setup: provider, key or sign-in, connection test, model. */
export default function SetupView({ onDefer, onFinish, onAdd }: SetupViewProps) {
  const [step, setStep] = useState<SetupStepId | null>(null)
  const [types, setTypes] = useState<ProviderType[]>([])
  const [existing, setExisting] = useState<ProviderEntry[]>([])
  const [loadError, setLoadError] = useState<string | null>(null)

  const [type, setType] = useState<ProviderType | null>(null)
  const [name, setName] = useState('')
  const [values, setValues] = useState<Record<string, string>>({})
  const [created, setCreated] = useState(false)
  const [busy, setBusy] = useState(false)
  const [connectError, setConnectError] = useState<string | null>(null)
  const [testResult, setTestResult] = useState<ProviderTestResult | null>(null)

  const [provider, setProvider] = useState('')
  const [models, setModels] = useState<LocalModel[] | null>(null)
  const [modelError, setModelError] = useState<string | null>(null)
  const [query, setQuery] = useState('')
  const [model, setModel] = useState('')
  const [finishError, setFinishError] = useState<string | null>(null)

  const load = useCallback(async () => {
    setLoadError(null)
    try {
      const [t, p] = await Promise.all([providerTypes(), listProviders()])
      setTypes(t)
      setExisting(p)
      setStep(s => s ?? (p.length > 0 ? SetupStep.Model : SetupStep.Welcome))
      if (p.length > 0) setProvider(prev => prev || p[0].name)
    } catch (err) {
      setLoadError(errorText(err))
    }
  }, [])
  useEffect(() => { void load() }, [load])

  const loadModels = useCallback(async (p: string) => {
    setModels(null)
    setModelError(null)
    try {
      setModels(await listProviderModels(p))
    } catch (err) {
      setModelError(errorText(err))
    }
  }, [])
  useEffect(() => { if (step === SetupStep.Model && provider) void loadModels(provider) }, [step, provider, loadModels])

  const pick = (t: ProviderType) => {
    setType(t)
    setName(existing.some(p => p.name === t.id) ? `${t.id}-2` : t.id)
    setValues(initialValues(t))
    setCreated(false)
    setTestResult(null)
    setConnectError(null)
    setStep(SetupStep.Connect)
  }

  const toModel = (p: string) => {
    setProvider(p)
    setModel('')
    setQuery('')
    setStep(SetupStep.Model)
  }

  const connect = async () => {
    if (!type) return
    setBusy(true)
    setConnectError(null)
    setTestResult(null)
    try {
      if (created) await updateProvider(name, values)
      else await createProvider(name, type.id, values)
      setCreated(true)
      const res = await testProvider({ name })
      if (res.ok) {
        toModel(name)
        return
      }
      setTestResult(res)
    } catch (err) {
      setConnectError(saveErrorText(err))
    } finally {
      setBusy(false)
    }
  }

  const finish = async () => {
    const m = model.trim()
    if (!provider || !m) return
    setBusy(true)
    setFinishError(null)
    try {
      await setDefaultModel(provider, m)
      setStep(SetupStep.Done)
    } catch (err) {
      setFinishError(errorText(err))
    } finally {
      setBusy(false)
    }
  }

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    return (models ?? []).filter(m => !q || m.id.toLowerCase().includes(q) || (m.name ?? '').toLowerCase().includes(q))
  }, [models, query])

  const device = type ? deviceAuthKindFor(type.id) : null
  const providerNames = existing.map(p => p.name).concat(created && !existing.some(p => p.name === name) ? [name] : [])

  let body: React.ReactNode = null
  if (loadError) {
    body = (
      <div role="alert" className="space-y-3 text-sm text-destructive">
        <p>{loadError}</p>
        <Button variant="outline" onClick={() => { void load() }}><RotateCcw className="size-4" aria-hidden /> Retry</Button>
      </div>
    )
  } else if (!step) {
    body = <Loader2 className="size-6 animate-spin text-primary" aria-label="Loading" />
  } else if (step === SetupStep.Welcome) {
    body = (
      <div className="space-y-6 text-center">
        <div className="mx-auto flex size-14 items-center justify-center rounded-2xl bg-primary/10 text-primary"><Sparkles className="size-7" aria-hidden /></div>
        <div className="space-y-2">
          <h1 className="text-3xl font-semibold tracking-tight text-foreground">Welcome to Astonish</h1>
          <p className="text-sm text-muted-foreground">Set up a model to start coding. Your keys stay on this Mac, encrypted.</p>
        </div>
        <div className="flex justify-center gap-2">
          <Button onClick={() => setStep(SetupStep.Provider)}>Get started</Button>
          <Button variant="ghost" onClick={onDefer}>Set up later</Button>
        </div>
      </div>
    )
  } else if (step === SetupStep.Provider) {
    body = (
      <div className="space-y-4">
        <h1 className="text-xl font-semibold text-foreground">Choose a provider</h1>
        <ProviderTypePicker types={types} onPick={pick} />
        <div className="flex gap-2">
          <Button variant="ghost" onClick={() => setStep(SetupStep.Welcome)}><ArrowLeft className="size-4" aria-hidden /> Back</Button>
          <Button variant="ghost" onClick={onDefer}>Set up later</Button>
        </div>
      </div>
    )
  } else if (step === SetupStep.Connect && type) {
    body = (
      <div className="space-y-4">
        <h1 className="text-xl font-semibold text-foreground">Connect {type.displayName}</h1>
        {device ? (
          <div className="space-y-3">
            <ProviderFields type={{ ...type, fields: [] }} mode="create" name={name} onNameChange={setName} values={values} onChange={setValues} />
            {validProviderName(name) && <DeviceCodeSignIn key={name} kind={device} name={name} onDone={p => { setCreated(true); toModel(p) }} />}
          </div>
        ) : (
          <>
            <ProviderFields type={type} mode={created ? 'edit' : 'create'} name={name} onNameChange={setName} values={values} onChange={setValues}
              secretsSet={created ? Object.fromEntries(type.fields.filter(f => f.secret).map(f => [f.key, true])) : {}} disabled={busy} />
            {connectError && <p role="alert" className="text-xs text-destructive">{connectError}</p>}
            {testResult && !testResult.ok && (
              <div className="space-y-2">
                <TestResult result={testResult} />
                <div className="flex gap-2">
                  <Button size="sm" variant="outline" onClick={() => { void connect() }} disabled={busy}>Edit and retry</Button>
                  <Button size="sm" variant="ghost" onClick={() => toModel(name)}>Continue anyway</Button>
                </div>
              </div>
            )}
            {!(testResult && !testResult.ok) && (
              <Button onClick={() => { void connect() }}
                disabled={busy || !fieldsComplete(type, values, created ? 'edit' : 'create', created ? Object.fromEntries(type.fields.map(f => [f.key, true])) : {}) || !validProviderName(name)}>
                {busy && <Loader2 className="size-4 animate-spin" aria-hidden />} Continue
              </Button>
            )}
          </>
        )}
        <Button variant="ghost" onClick={() => setStep(SetupStep.Provider)}><ArrowLeft className="size-4" aria-hidden /> Back</Button>
      </div>
    )
  } else if (step === SetupStep.Model) {
    body = (
      <div className="space-y-4">
        <h1 className="text-xl font-semibold text-foreground">Choose a model</h1>
        {providerNames.length > 1 && (
          <Select value={provider} onValueChange={p => { setProvider(p); setModel('') }}>
            <SelectTrigger aria-label="Provider" className="h-8 w-56 text-xs"><SelectValue /></SelectTrigger>
            <SelectContent>{providerNames.map(p => <SelectItem key={p} value={p}>{p}</SelectItem>)}</SelectContent>
          </Select>
        )}
        {modelError ? (
          <div role="alert" className="space-y-2 text-sm text-destructive">
            <p>{modelError}</p>
            <Button size="sm" variant="outline" onClick={() => { void loadModels(provider) }}><RotateCcw className="size-3.5" aria-hidden /> Retry</Button>
          </div>
        ) : !models ? (
          <p className="flex items-center gap-2 text-sm text-muted-foreground"><Loader2 className="size-4 animate-spin" aria-hidden /> Loading models…</p>
        ) : models.length === 0 ? (
          <div className="space-y-2">
            <p className="text-sm text-muted-foreground">This provider returned no models. Enter a model id:</p>
            <Input aria-label="Model id" value={model} onChange={e => setModel(e.target.value)} />
          </div>
        ) : (
          <div className="space-y-2">
            <div className="relative">
              <Search className="absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" aria-hidden />
              <Input aria-label="Search models" placeholder="Search models" className="pl-8" value={query} onChange={e => setQuery(e.target.value)} />
            </div>
            <ul role="listbox" aria-label="Models" className="max-h-72 space-y-1 overflow-y-auto">
              {filtered.map(m => (
                <li key={m.id}>
                  <button type="button" role="option" aria-selected={model === m.id} onClick={() => setModel(m.id)}
                    className={cn('w-full rounded-md border px-3 py-1.5 text-left font-mono text-xs transition',
                      model === m.id ? 'border-primary bg-primary/10 text-foreground' : 'border-transparent text-foreground hover:bg-muted')}>
                    {m.id}
                  </button>
                </li>
              ))}
            </ul>
          </div>
        )}
        {finishError && <p role="alert" className="text-xs text-destructive">{finishError}</p>}
        <div className="flex gap-2">
          <Button onClick={() => { void finish() }} disabled={busy || !model.trim()}>{busy && <Loader2 className="size-4 animate-spin" aria-hidden />} Finish</Button>
          {existing.length === 0 && <Button variant="ghost" onClick={() => setStep(type ? SetupStep.Connect : SetupStep.Provider)}><ArrowLeft className="size-4" aria-hidden /> Back</Button>}
          <Button variant="ghost" onClick={onDefer}>Set up later</Button>
        </div>
      </div>
    )
  } else if (step === SetupStep.Done) {
    body = (
      <div className="space-y-6 text-center">
        <div className="mx-auto flex size-14 items-center justify-center rounded-2xl bg-[color:var(--success)]/10 text-[color:var(--success)]"><CheckCircle2 className="size-7" aria-hidden /></div>
        <div className="space-y-2">
          <h1 className="text-2xl font-semibold text-foreground">You're ready</h1>
          <p className="text-sm text-muted-foreground">Add a folder to start.</p>
        </div>
        <div className="flex justify-center gap-2">
          <Button onClick={() => { onFinish(); onAdd() }}><FolderPlus className="size-4" aria-hidden /> Add a folder</Button>
          <Button variant="ghost" onClick={onFinish}>Close</Button>
        </div>
      </div>
    )
  }

  return (
    <div className="flex h-screen items-center justify-center overflow-y-auto bg-background px-6 py-10" data-testid="setup-view">
      <div className="w-full max-w-lg">{body}</div>
    </div>
  )
}
