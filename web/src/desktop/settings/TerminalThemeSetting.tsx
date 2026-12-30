import { useEffect, useState } from 'react'

import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { getTerminalTheme, setTerminalTheme, type ThemeState } from '../localSettings'
import { errorText } from './paneParts'

/** The `astonish code` terminal palette, shown in Settings → Appearance. */
export default function TerminalThemeSetting() {
  const [state, setState] = useState<ThemeState | null>(null)
  const [error, setError] = useState<string | null>(null)
  useEffect(() => {
    let live = true
    getTerminalTheme().then(s => { if (live) setState(s) }, err => { if (live) setError(errorText(err)) })
    return () => { live = false }
  }, [])
  const change = async (id: string) => {
    if (!state) return
    const prev = state
    setError(null)
    setState({ ...state, current: id })
    try {
      setState(await setTerminalTheme(id))
    } catch (err) {
      setState(prev)
      setError(errorText(err))
    }
  }
  return (
    <section className="space-y-2">
      <h3 className="text-sm font-medium text-foreground">Terminal theme (astonish code)</h3>
      {state && (
        <Select value={state.current} onValueChange={v => { void change(v) }}>
          <SelectTrigger aria-label="Terminal theme" className="h-8 w-56 text-xs"><SelectValue /></SelectTrigger>
          <SelectContent>{state.themes.map(t => <SelectItem key={t.id} value={t.id}>{t.label}{t.default ? ' (default)' : ''}</SelectItem>)}</SelectContent>
        </Select>
      )}
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
    </section>
  )
}
