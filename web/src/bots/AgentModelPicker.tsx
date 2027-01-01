import { useEffect, useRef, useState } from 'react'
import { AlertTriangle, ChevronDown, Cpu, Loader2, RotateCcw, Search } from 'lucide-react'

import { fetchAvailableProviders } from '@/api/studioChat'
import ProviderModelSelector from '@/components/ProviderModelSelector'
import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'

export const AGENT_MODEL_NO_PROVIDERS = 'No providers — configure in Settings'

const NO_PROVIDER_VALUE = '__none__'

export interface AgentModelPickerProps {
  /** The agent's chosen provider ('' = Default). */
  provider: string
  /** The agent's chosen model ('' = Default). */
  model: string
  /** What Default resolves to, e.g. "anthropic/claude" (shown when unset). */
  defaultLabel?: string
  disabled?: boolean
  /** Saves the choice ('' / '' = Default). Rejects with an Error to show it. */
  onSelect: (provider: string, model: string) => Promise<void>
  /** Accessible name of the agent, e.g. "Lead". */
  label?: string
}

/** The chip text: "Default · p/m" (or "Default") when unset, else "p · m". */
function agentModelLabel(provider: string, model: string, defaultLabel?: string): string {
  if (!provider && !model) return defaultLabel ? `Default · ${defaultLabel}` : 'Default'
  return model ? `${provider} · ${model}` : provider
}

/**
 * A compact model chip for one agent of a Bot's team: a popover with the
 * provider and a model browser, plus "Use default".
 */
export default function AgentModelPicker({ provider, model, defaultLabel, disabled, onSelect, label }: AgentModelPickerProps) {
  const wrapperRef = useRef<HTMLDivElement>(null)
  const [open, setOpen] = useState(false)
  const [providers, setProviders] = useState<string[] | null>(null)
  const [loading, setLoading] = useState(false)
  const [draftProvider, setDraftProvider] = useState('')
  const [draftModel, setDraftModel] = useState('')
  const [browse, setBrowse] = useState(false)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)

  // Load the provider list the first time the popover opens.
  useEffect(() => {
    if (!open || providers !== null) return
    let cancelled = false
    setLoading(true)
    fetchAvailableProviders()
      .then(list => { if (!cancelled) setProviders(list) })
      .catch(e => { if (!cancelled) { setProviders([]); setError(e instanceof Error ? e.message : 'Failed to load providers') } })
      .finally(() => { if (!cancelled) setLoading(false) })
    return () => { cancelled = true }
  }, [open, providers])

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

  const toggle = () => {
    if (!open) {
      setDraftProvider(provider)
      setDraftModel(model)
      setError(null)
    }
    setOpen(!open)
  }

  const apply = async (p: string, m: string) => {
    setSaving(true)
    setError(null)
    try {
      await onSelect(p, m)
      setOpen(false)
      setBrowse(false)
    } catch (e) {
      setError(e instanceof Error ? e.message : 'Failed to save model')
    } finally {
      setSaving(false)
    }
  }

  const text = agentModelLabel(provider, model, defaultLabel)
  const list = Array.from(new Set([...(providers ?? []), ...(provider ? [provider] : [])])).sort()
  const noProviders = !loading && providers !== null && list.length === 0
  const who = label || 'agent'

  return (
    <div ref={wrapperRef} className="relative inline-flex min-w-0 flex-col items-end gap-0.5" data-testid="agent-model-picker">
      <Button
        type="button"
        variant="ghost"
        size="sm"
        disabled={disabled || saving}
        onClick={toggle}
        className="h-6 max-w-48 gap-1 rounded-md px-1.5 text-[11px] font-normal text-muted-foreground hover:text-foreground"
        aria-label={`Model for ${who}: ${text}`}
        title={`Model for ${who}`}
      >
        {saving ? <Loader2 className="size-3 animate-spin" aria-label="Saving model" /> : <Cpu className="size-3" aria-hidden />}
        <span className="truncate" data-testid="agent-model-picker-label">{text}</span>
        <ChevronDown className="size-3 shrink-0" aria-hidden />
      </Button>
      {error && !open && (
        <span className="inline-flex max-w-48 items-center gap-1 text-[11px] text-destructive" role="alert" data-testid="agent-model-picker-error">
          <AlertTriangle className="size-3 shrink-0" aria-hidden /> <span className="truncate" title={error}>{error}</span>
        </span>
      )}
      {open && (
        <div className="absolute right-0 top-full z-50 mt-1 w-72 rounded-lg border border-border bg-popover p-3 text-left text-popover-foreground shadow-[var(--shadow-elevated)]" data-testid="agent-model-picker-popover">
          <p className="mb-2 text-[10px] text-muted-foreground">Model for the {who}; it applies from the next turn.</p>
          {loading ? (
            <p className="flex items-center gap-1.5 text-xs text-muted-foreground"><Loader2 className="size-3 animate-spin" aria-hidden /> Loading providers…</p>
          ) : noProviders ? (
            <p className="text-xs text-muted-foreground" data-testid="agent-model-picker-empty">{AGENT_MODEL_NO_PROVIDERS}</p>
          ) : (
            <>
              <div className="mb-2 space-y-1.5">
                <Label className="text-xs">Provider</Label>
                <Select
                  value={draftProvider || NO_PROVIDER_VALUE}
                  onValueChange={(v) => { setDraftProvider(v === NO_PROVIDER_VALUE ? '' : v); setDraftModel('') }}
                >
                  <SelectTrigger role="combobox" aria-label="Provider" className="h-8 w-full bg-background text-sm">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value={NO_PROVIDER_VALUE}>(default)</SelectItem>
                    {list.map(p => <SelectItem key={p} value={p}>{p}</SelectItem>)}
                  </SelectContent>
                </Select>
              </div>
              <div className="mb-2 space-y-1.5">
                <Label className="text-xs">Model</Label>
                <Button
                  type="button"
                  variant="outline"
                  onClick={() => draftProvider && setBrowse(true)}
                  disabled={!draftProvider}
                  className="h-8 w-full justify-between gap-2 bg-background font-normal"
                  title={!draftProvider ? 'Select a provider first' : 'Browse models'}
                >
                  <span className="break-all text-left">{draftModel || (draftProvider ? 'Click to browse models…' : 'Select provider first')}</span>
                  <Search className="size-3 shrink-0 text-muted-foreground" aria-hidden />
                </Button>
              </div>
            </>
          )}
          {error && (
            <p className="mb-2 flex items-center gap-1 text-[11px] text-destructive" role="alert" data-testid="agent-model-picker-error">
              <AlertTriangle className="size-3 shrink-0" aria-hidden /> {error}
            </p>
          )}
          <div className="flex items-center justify-between gap-2">
            {provider || model ? (
              <Button type="button" variant="ghost" size="sm" disabled={saving} onClick={() => { void apply('', '') }} className="h-7 px-2 text-xs">
                <RotateCcw className="size-3" aria-hidden /> Use default
              </Button>
            ) : <span />}
            {!noProviders && !loading && (
              <Button
                type="button"
                size="sm"
                onClick={() => { void apply(draftProvider, draftModel) }}
                disabled={saving || (!!draftProvider && !draftModel)}
                className="ml-auto h-7 px-3 text-xs"
              >
                {saving && <Loader2 className="size-3 animate-spin" aria-hidden />}
                Save
              </Button>
            )}
          </div>
        </div>
      )}
      <ProviderModelSelector
        isOpen={browse}
        onClose={() => setBrowse(false)}
        onSelect={(id) => { setDraftModel(id); setBrowse(false) }}
        currentModel={draftModel}
        provider={draftProvider}
      />
    </div>
  )
}
