import { useCallback, useEffect, useState } from 'react'
import { AlertCircle, Bot as BotIcon, Loader2 } from 'lucide-react'

import { getBot, type BotView } from '@/api/bots'
import { buildPath, type BotRouteScope } from '@/hooks/useHashRouter'
import BotRoster from './BotRoster'
import BotWorkspace from './BotWorkspace'
import NewBotDialog from './NewBotDialog'

export interface BotsAppProps {
  theme: 'dark' | 'light'
  scope?: BotRouteScope | string
  botId?: string
  onNavigate: (path: string) => void
}

/** The Bots area: roster on the left, the selected Bot's workspace (or the home) on the right. */
export default function BotsApp({ theme, botId = '', onNavigate }: BotsAppProps) {
  const [refresh, setRefresh] = useState(0)
  const [bot, setBot] = useState<BotView | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [showNew, setShowNew] = useState(false)
  const reloadRoster = useCallback(() => setRefresh(n => n + 1), [])
  const open = useCallback((b: BotView) => {
    setShowNew(false)
    onNavigate(buildPath('bots', { botScope: b.scope, botId: b.id }))
  }, [onNavigate])

  useEffect(() => {
    if (!botId) { setBot(null); setError(null); return }
    let cancelled = false
    setBot(prev => (prev?.id === botId ? prev : null))
    setError(null)
    getBot(botId)
      .then(b => { if (!cancelled) setBot(b) })
      .catch(err => { if (!cancelled) setError(err instanceof Error ? err.message : String(err)) })
    return () => { cancelled = true }
  }, [botId])

  const created = (b: BotView) => {
    reloadRoster()
    open(b)
  }

  let main: React.ReactNode
  if (botId && !showNew) {
    main = error ? (
      <div className="flex flex-1 flex-col items-center justify-center gap-2 text-sm text-destructive" role="alert">
        <AlertCircle className="size-5" aria-hidden /> {error}
      </div>
    ) : bot ? (
      <BotWorkspace
        key={bot.id}
        bot={bot}
        theme={theme}
        onChanged={reloadRoster}
        onDeleted={() => { reloadRoster(); onNavigate(buildPath('bots')) }}
      />
    ) : (
      <div className="flex flex-1 items-center justify-center"><Loader2 className="size-5 animate-spin text-primary" aria-label="Loading Bot" /></div>
    )
  } else {
    main = (
      <div className="flex flex-1 flex-col items-center justify-center gap-6 overflow-y-auto p-8" data-testid="bots-home">
        <div className="space-y-1 text-center">
          <BotIcon className="mx-auto size-8 text-primary" aria-hidden />
          <h1 className="text-xl font-semibold text-foreground">Bots</h1>
          <p className="text-sm text-muted-foreground">Each Bot is an Employee with its own workspace, memory and team of specialists.</p>
        </div>
        <NewBotDialog large onCreated={created} onCancel={showNew && botId ? () => setShowNew(false) : undefined} />
      </div>
    )
  }

  return (
    <div className="flex h-full min-h-0 flex-1" data-testid="bots-view">
      <BotRoster selectedId={botId} onSelect={open} onNew={() => setShowNew(true)} refreshSignal={refresh} />
      <main className="flex min-w-0 flex-1 flex-col">{main}</main>
    </div>
  )
}
