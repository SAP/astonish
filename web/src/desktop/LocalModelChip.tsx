import { useCallback, useEffect, useState } from 'react'
import { AlertCircle, ChevronDown, Cpu, Loader2, RotateCcw, Search, Settings2 } from 'lucide-react'

import ProviderModelSelector, { type Model } from '@/components/ProviderModelSelector'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'

export const CHOOSE_MODEL_TEXT = 'Choose a model'

export interface LocalModelChipProps {
  provider: string
  model: string
  configured: boolean
  /** Configured provider names (loaded when the popover opens). */
  providers: string[]
  /** Called when the popover opens (load the provider list). */
  onOpen?: () => void
  disabled?: boolean
  disabledReason?: string
  loadModels: (provider: string) => Promise<Model[]>
  onSelect: (provider: string, model: string) => Promise<void>
  onManageProviders?: () => void
}

/** The composer's model chip: shows provider · model and switches it. */
export default function LocalModelChip({
  provider, model, configured, providers, onOpen, disabled, disabledReason, loadModels, onSelect, onManageProviders,
}: LocalModelChipProps) {
  const [open, setOpen] = useState(false)
  const [selected, setSelected] = useState(provider)
  const [browsing, setBrowsing] = useState(false)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [last, setLast] = useState<{ provider: string; model: string } | null>(null)

  // The provider choice starts from the current provider each time the
  // popover opens. It is not reset when the popover closes: "Browse models"
  // closes it and must keep browsing the provider just picked.
  const openPopover = useCallback((o: boolean) => {
    if (o) setSelected(provider || providers[0] || '')
    setOpen(o)
    if (o) onOpen?.()
  }, [provider, providers, onOpen])
  useEffect(() => { if (!selected && providers[0]) setSelected(providers[0]) }, [providers, selected])

  const choose = useCallback(async (p: string, m: string) => {
    setLast({ provider: p, model: m })
    setSaving(true)
    setError(null)
    try {
      await onSelect(p, m)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }, [onSelect])

  const label = configured && provider ? `${provider} · ${model || 'default'}` : CHOOSE_MODEL_TEXT
  const loadSelected = useCallback(() => loadModels(selected), [loadModels, selected])

  return (
    <div className="inline-flex min-w-0 max-w-full items-center gap-1.5">
      <Popover open={open} onOpenChange={openPopover}>
        <PopoverTrigger asChild>
          {/* The same trigger as the Cloud composer's CodeModelChip: a ghost
              button with the Cpu icon, no pill border or background. */}
          <Button
            type="button"
            variant="ghost"
            size="sm"
            aria-label="Model"
            disabled={disabled || saving}
            title={disabled ? disabledReason : label}
            className="h-7 min-w-0 max-w-full gap-1.5 rounded-lg px-2 text-xs text-muted-foreground hover:text-foreground"
            data-testid="local-model-chip"
          >
            {saving ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Cpu className="size-3.5" aria-hidden />}
            {!configured && <span className="size-1.5 shrink-0 rounded-full bg-[color:var(--warning)]" aria-hidden />}
            <span className="truncate">{label}</span>
            <ChevronDown className="size-3 shrink-0" aria-hidden />
          </Button>
        </PopoverTrigger>
        <PopoverContent align="start" className="w-72 space-y-3 p-3" onEscapeKeyDown={() => setOpen(false)}>
          {providers.length === 0 ? (
            <div className="space-y-2 text-xs text-muted-foreground">
              <p>No providers yet</p>
              {onManageProviders && (
                <Button size="sm" variant="outline" onClick={() => { setOpen(false); onManageProviders() }}>
                  <Settings2 className="size-3.5" aria-hidden /> Manage providers…
                </Button>
              )}
            </div>
          ) : (
            <>
              <div className="space-y-1">
                <span className="text-[11px] font-medium text-muted-foreground">Provider</span>
                <Select value={selected} onValueChange={setSelected}>
                  <SelectTrigger aria-label="Provider" className="h-8 text-xs"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    {providers.map(p => <SelectItem key={p} value={p}>{p}</SelectItem>)}
                  </SelectContent>
                </Select>
              </div>
              <Button size="sm" className="w-full" disabled={!selected} onClick={() => { setOpen(false); setBrowsing(true) }}>
                <Search className="size-3.5" aria-hidden /> Browse models
              </Button>
              {onManageProviders && (
                <Button size="sm" variant="ghost" className="w-full" onClick={() => { setOpen(false); onManageProviders() }}>
                  <Settings2 className="size-3.5" aria-hidden /> Manage providers…
                </Button>
              )}
            </>
          )}
        </PopoverContent>
      </Popover>
      {error && (
        <span role="alert" className="inline-flex items-center gap-1 text-[11px] text-destructive">
          <AlertCircle className="size-3" aria-hidden /> Could not switch the model: {error}
          {last && (
            <button type="button" className="inline-flex items-center gap-0.5 underline" onClick={() => { void choose(last.provider, last.model) }}>
              <RotateCcw className="size-3" aria-hidden /> Retry
            </button>
          )}
        </span>
      )}
      <ProviderModelSelector
        isOpen={browsing}
        onClose={() => setBrowsing(false)}
        onSelect={id => { void choose(selected, id) }}
        currentModel={selected === provider ? model : undefined}
        provider={selected}
        loadModels={loadSelected}
      />
    </div>
  )
}
