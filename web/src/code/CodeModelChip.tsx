import { useEffect, useMemo, useRef, useState } from 'react'
import { AlertTriangle, ChevronDown, Cpu, Loader2, RotateCcw, Search } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { fetchAvailableProviders, fetchSessionModelStatus, patchSessionModel, type SessionModelStatus } from '@/api/studioChat'
import ProviderModelSelector from '@/components/ProviderModelSelector'
import { CodeMode, codeModeInfo, type CodeModeId } from './codeModes'

const DEFAULT_PROVIDER_VALUE = '__default__'

const NO_PROVIDERS_TEXT = 'No providers — configure in Settings'

export interface CodeModelChipProps {
  /** Open session: the chip loads and persists that session's pin for `mode`. */
  sessionId?: string
  mode: CodeModeId
  disabled?: boolean
  /** Without a session: the chosen model (null = the default). */
  value?: { provider: string; model: string } | null
  /** Without a session: reports the choice ('' / '' = the default). */
  onChange?: (provider: string, model: string) => void
}

/** True when the mode has no pin of its own and inherits the Normal model. */
function inheritsNormal(status: SessionModelStatus | null, mode: CodeModeId): boolean {
  if (!status || mode === CodeMode.Normal) return false
  const pin = status.modes?.[mode]
  return !pin || !pin.pinnedProvider
}

function ownPin(status: SessionModelStatus | null, mode: CodeModeId): { provider: string; model: string } {
  if (!status) return { provider: '', model: '' }
  if (mode === CodeMode.Normal) return { provider: status.pinnedProvider || '', model: status.pinnedModel || '' }
  const pin = status.modes?.[mode]
  return { provider: pin?.pinnedProvider || '', model: pin?.pinnedModel || '' }
}

/**
 * Code Cloud composer model chip: shows and sets the model for the selected
 * mode. With a session it reads/writes that session's per-mode pin; on the
 * home (no session yet) it reports the pick through onChange.
 */
export default function CodeModelChip({ sessionId, mode, disabled, value, onChange }: CodeModelChipProps) {
  const wrapperRef = useRef<HTMLDivElement>(null)
  const [status, setStatus] = useState<SessionModelStatus | null>(null)
  const [homeProviders, setHomeProviders] = useState<string[] | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [open, setOpen] = useState(false)
  const [provider, setProvider] = useState('')
  const [model, setModel] = useState('')
  const [browse, setBrowse] = useState(false)
  const [saving, setSaving] = useState(false)

  // Session: load the status for this mode (reload when the mode changes).
  useEffect(() => {
    if (!sessionId) return
    let cancelled = false
    setLoading(true)
    setError(null)
    fetchSessionModelStatus(sessionId, mode)
      .then(s => { if (!cancelled) setStatus(s) })
      .catch(e => { if (!cancelled) setError(e instanceof Error ? e.message : 'Failed to load model') })
      .finally(() => { if (!cancelled) setLoading(false) })
    return () => { cancelled = true }
  }, [sessionId, mode])

  // Home: load the provider list once.
  useEffect(() => {
    if (sessionId) return
    let cancelled = false
    setLoading(true)
    fetchAvailableProviders()
      .then(list => { if (!cancelled) setHomeProviders(list) })
      .catch(e => { if (!cancelled) { setHomeProviders([]); setError(e instanceof Error ? e.message : 'Failed to load providers') } })
      .finally(() => { if (!cancelled) setLoading(false) })
    return () => { cancelled = true }
  }, [sessionId])

  const current = useMemo(
    () => (sessionId ? ownPin(status, mode) : { provider: value?.provider || '', model: value?.model || '' }),
    [sessionId, status, mode, value?.provider, value?.model],
  )

  const providers = useMemo(() => {
    const set = new Set<string>(sessionId ? status?.availableProviders || [] : homeProviders || [])
    if (current.provider) set.add(current.provider)
    return Array.from(set).sort()
  }, [sessionId, status?.availableProviders, homeProviders, current.provider])

  const noProviders = !loading && providers.length === 0 && (sessionId ? !!status : homeProviders !== null)

  const resetDraft = () => {
    setProvider(current.provider)
    setModel(current.model)
  }

  useEffect(() => {
    if (!open) return
    function handleClickOutside(e: MouseEvent) {
      const target = e.target as HTMLElement | null
      if (!target) return
      // Portaled children (provider select, model browser dialog) are not
      // inside the wrapper; clicks there must keep the popover and its draft.
      if (target.closest('[data-slot="select-content"], [data-radix-select-content], [role="listbox"], [data-slot="dialog-content"], [data-slot="dialog-overlay"], [role="dialog"]')) return
      if (browse) return
      if (wrapperRef.current && !wrapperRef.current.contains(target)) {
        setBrowse(false)
        setOpen(false)
      }
    }
    document.addEventListener('mousedown', handleClickOutside)
    return () => document.removeEventListener('mousedown', handleClickOutside)
  }, [open, browse])

  const apply = async (p: string, m: string) => {
    setError(null)
    if (!sessionId) {
      onChange?.(p, m)
      setOpen(false)
      return
    }
    setSaving(true)
    try {
      const patched = await patchSessionModel(sessionId, p, m, mode)
      setStatus(prev => {
        const base = prev ?? { ...patched, availableProviders: [] }
        const next: SessionModelStatus = {
          ...base,
          effectiveProvider: patched.effectiveProvider,
          effectiveModel: patched.effectiveModel,
          credentialsAvailable: patched.credentialsAvailable,
          availableProviders: base.availableProviders,
        }
        if (mode === CodeMode.Normal) {
          next.pinnedProvider = patched.pinnedProvider
          next.pinnedModel = patched.pinnedModel
        }
        next.modes = { ...(base.modes ?? {}) }
        if (patched.pinnedProvider) next.modes[mode] = { pinnedProvider: patched.pinnedProvider, pinnedModel: patched.pinnedModel }
        else delete next.modes[mode]
        return next
      })
      setOpen(false)
    } catch (e) {
      setError(e instanceof Error ? e.message : 'Failed to save model')
    } finally {
      setSaving(false)
    }
  }

  let label: string
  if (sessionId) {
    label = status?.effectiveProvider
      ? `${status.effectiveProvider} · ${status.effectiveModel}`
      : 'Default'
    if (status && inheritsNormal(status, mode)) label += ' (from Normal)'
  } else {
    label = value?.provider && value.model ? `${value.provider} · ${value.model}` : 'Default'
  }

  const modeLabel = codeModeInfo(mode).label
  const resetLabel = sessionId && mode !== CodeMode.Normal ? 'Use Normal model' : 'Use default'

  return (
    <div ref={wrapperRef} className="relative inline-flex items-center gap-1.5" data-testid="code-model-chip">
      {noProviders ? (
        <span className="inline-flex h-7 items-center gap-1.5 rounded-lg px-2 text-xs text-muted-foreground" data-testid="code-model-chip-empty">
          <Cpu className="size-3.5" aria-hidden /> {NO_PROVIDERS_TEXT}
        </span>
      ) : (
        <Button
          type="button"
          variant="ghost"
          size="sm"
          disabled={disabled || (loading && !status && !homeProviders)}
          onClick={() => { if (!open) resetDraft(); setOpen(!open) }}
          className="h-7 max-w-64 gap-1.5 rounded-lg px-2 text-xs text-muted-foreground hover:text-foreground"
          title={`Model for ${modeLabel} mode`}
          aria-label={`Model: ${label}`}
        >
          {loading ? <Loader2 className="size-3.5 animate-spin" aria-label="Loading model" /> : <Cpu className="size-3.5" aria-hidden />}
          <span className="truncate" data-testid="code-model-chip-label">{label}</span>
          <ChevronDown className="size-3 shrink-0" aria-hidden />
        </Button>
      )}
      {error && (
        <span className="inline-flex items-center gap-1 text-xs text-destructive" data-testid="code-model-chip-error">
          <AlertTriangle className="size-3" aria-hidden /> {error}
        </span>
      )}
      {open && !noProviders && (
        <div className="absolute bottom-full left-0 z-50 mb-1 w-max min-w-72 max-w-md rounded-lg border border-border bg-popover p-3 text-popover-foreground shadow-[var(--shadow-elevated)]">
          <p className="mb-2 text-[10px] text-muted-foreground">Model for {modeLabel} mode{sessionId ? ' in this session' : ' of the new session'}</p>
          <div className="mb-2 space-y-1.5">
            <Label className="text-xs">Provider</Label>
            <Select
              value={provider || DEFAULT_PROVIDER_VALUE}
              onValueChange={(v) => {
                setProvider(v === DEFAULT_PROVIDER_VALUE ? '' : v)
                setModel('')
              }}
            >
              <SelectTrigger role="combobox" className="h-8 w-full bg-background text-sm">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value={DEFAULT_PROVIDER_VALUE}>{sessionId && mode !== CodeMode.Normal ? '(Normal model)' : '(default)'}</SelectItem>
                {providers.map(p => (
                  <SelectItem key={p} value={p}>{p}</SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className="mb-2 space-y-1.5">
            <Label className="text-xs">Model</Label>
            <Button
              type="button"
              variant="outline"
              onClick={() => provider && setBrowse(true)}
              disabled={!provider}
              className="h-8 w-full justify-between gap-2 bg-background font-normal"
              title={!provider ? 'Select a provider first' : 'Browse models'}
            >
              <span className="break-all text-left">{model || (provider ? 'Click to browse models…' : 'Select provider first')}</span>
              <Search className="size-3 shrink-0 text-muted-foreground" />
            </Button>
          </div>
          <div className="flex items-center justify-between">
            {current.provider ? (
              <Button type="button" variant="ghost" size="sm" disabled={saving} onClick={() => { void apply('', '') }} className="h-7 px-2 text-xs">
                <RotateCcw className="size-3" /> {resetLabel}
              </Button>
            ) : (
              <span />
            )}
            <Button
              type="button"
              size="sm"
              onClick={() => { void apply(provider, model) }}
              disabled={saving || (!!provider && !model)}
              className="ml-auto h-7 px-3 text-xs"
            >
              {saving && <Loader2 className="size-3 animate-spin" aria-hidden />}
              Save
            </Button>
          </div>
        </div>
      )}
      <ProviderModelSelector
        isOpen={browse}
        onClose={() => setBrowse(false)}
        onSelect={(id) => { setModel(id); setBrowse(false) }}
        currentModel={model}
        provider={provider}
      />
    </div>
  )
}
