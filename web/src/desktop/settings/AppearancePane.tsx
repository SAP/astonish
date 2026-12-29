import { useEffect, useState } from 'react'

import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { cn } from '@/lib/utils'
import { BRAND_THEME_META, shippedBrandThemes, type BrandTheme } from '@/themes/brandTheme'
import {
  AppearanceMode, applyAppearance, loadAppearance, saveAppearance, watchSystemAppearance,
  type Appearance, type AppearanceModeId,
} from '../appearance'

const MODES: Array<{ id: AppearanceModeId; label: string }> = [
  { id: AppearanceMode.System, label: 'System' },
  { id: AppearanceMode.Light, label: 'Light' },
  { id: AppearanceMode.Dark, label: 'Dark' },
]

export interface AppearancePaneProps {
  /** Extra controls appended below (the terminal theme). */
  children?: React.ReactNode
}

/** Settings → Appearance: light/dark mode and brand theme, applied immediately. */
export default function AppearancePane({ children }: AppearancePaneProps) {
  const [a, setA] = useState<Appearance>(loadAppearance)
  const update = (next: Appearance) => {
    setA(next)
    saveAppearance(next)
    applyAppearance(next)
  }
  useEffect(() => {
    if (a.mode !== AppearanceMode.System) return
    return watchSystemAppearance(() => applyAppearance(a))
  }, [a])

  return (
    <div className="space-y-5">
      <h2 className="text-lg font-semibold text-foreground">Appearance</h2>
      <section className="space-y-2">
        <h3 className="text-sm font-medium text-foreground">Mode</h3>
        <div role="radiogroup" aria-label="Mode" className="inline-flex rounded-lg border border-border p-0.5">
          {MODES.map(m => (
            <button key={m.id} type="button" role="radio" aria-checked={a.mode === m.id}
              onClick={() => update({ ...a, mode: m.id })}
              className={cn('rounded-md px-3 py-1 text-xs font-medium transition', a.mode === m.id ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:text-foreground')}>
              {m.label}
            </button>
          ))}
        </div>
      </section>
      <section className="space-y-2">
        <h3 className="text-sm font-medium text-foreground">Brand theme</h3>
        <Select value={a.brand} onValueChange={v => update({ ...a, brand: v as BrandTheme })}>
          <SelectTrigger aria-label="Brand theme" className="h-8 w-56 text-xs"><SelectValue /></SelectTrigger>
          <SelectContent>
            {shippedBrandThemes().map(id => <SelectItem key={id} value={id}>{BRAND_THEME_META[id].label} — {BRAND_THEME_META[id].tone}</SelectItem>)}
          </SelectContent>
        </Select>
      </section>
      {children}
    </div>
  )
}
