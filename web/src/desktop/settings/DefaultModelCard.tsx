import { useEffect, useState } from 'react'
import { Check, Search } from 'lucide-react'

import ProviderModelSelector from '@/components/ProviderModelSelector'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import type { ConfigSummary } from '../localEngine'
import { listProviderModels, setDefaultModel, type ProviderEntry } from '../localSettings'

export interface DefaultModelCardProps {
  providers: ProviderEntry[]
  config: ConfigSummary | null
  onChanged: () => void
}

/** Chooses the default provider and model (used by new sessions and `astonish code`). */
export default function DefaultModelCard({ providers, config, onChanged }: DefaultModelCardProps) {
  const [provider, setProvider] = useState(config?.defaultProvider || providers[0]?.name || '')
  const [browsing, setBrowsing] = useState(false)
  const [saved, setSaved] = useState(false)
  const [error, setError] = useState<string | null>(null)
  useEffect(() => {
    if (!providers.some(p => p.name === provider)) setProvider(config?.defaultProvider || providers[0]?.name || '')
  }, [providers, provider, config])

  const choose = async (model: string) => {
    setError(null)
    setSaved(false)
    try {
      await setDefaultModel(provider, model)
      setSaved(true)
      onChanged()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  if (providers.length === 0) return null
  const current = config?.configured ? `${config.defaultProvider} · ${config.defaultModel}` : 'Not set'
  return (
    <section className="space-y-3 rounded-xl border border-border bg-card p-4">
      <h3 className="text-sm font-semibold text-foreground">Default model</h3>
      <p className="text-xs text-muted-foreground">Used by new sessions here and by <code>astonish code</code>. Current: <span className="text-foreground">{current}</span></p>
      <div className="flex flex-wrap items-center gap-2">
        <Select value={provider} onValueChange={setProvider}>
          <SelectTrigger aria-label="Default provider" className="h-8 w-48 text-xs"><SelectValue /></SelectTrigger>
          <SelectContent>{providers.map(p => <SelectItem key={p.name} value={p.name}>{p.name}</SelectItem>)}</SelectContent>
        </Select>
        <Button size="sm" variant="outline" disabled={!provider} onClick={() => setBrowsing(true)}>
          <Search className="size-3.5" aria-hidden /> Browse models
        </Button>
        {saved && <span className="inline-flex items-center gap-1 text-xs text-[color:var(--success)]"><Check className="size-3.5" aria-hidden /> Saved</span>}
      </div>
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      <ProviderModelSelector isOpen={browsing} onClose={() => setBrowsing(false)} onSelect={id => { void choose(id) }}
        currentModel={provider === config?.defaultProvider ? config?.defaultModel : undefined} provider={provider}
        loadModels={() => listProviderModels(provider)} />
    </section>
  )
}
