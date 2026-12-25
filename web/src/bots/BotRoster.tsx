import { useCallback, useEffect, useState } from 'react'
import { AlertCircle, Plus, RotateCcw } from 'lucide-react'

import { botDotState, botTeamLine, listBots, type BotDotState, type BotView } from '@/api/bots'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

/** Roster poll interval while the page is visible. */
export const BOT_ROSTER_POLL_MS = 5000

export const BOT_ROSTER_EMPTY = 'No Bots yet. Create one and tell it what it should do.'

const DOT: Record<BotDotState, { className: string; label: string }> = {
  working: { className: 'animate-pulse bg-primary', label: 'Working' },
  waiting: { className: 'bg-[color:var(--warning)]', label: 'Waiting for you' },
  interrupted: { className: 'bg-destructive', label: 'Interrupted' },
  idle: { className: 'bg-muted-foreground/40', label: 'Idle' },
  paused: { className: 'border border-muted-foreground bg-transparent', label: 'Paused' },
  starting: { className: 'animate-pulse bg-muted-foreground', label: 'Starting' },
}

export function BotDot({ bot }: { bot: BotView }) {
  const state = botDotState(bot)
  const dot = DOT[state]
  return <span className={cn('size-2 shrink-0 rounded-full', dot.className)} role="img" aria-label={dot.label} data-testid={`bot-dot-${bot.id}`} data-state={state} />
}

export interface BotRosterProps {
  selectedId?: string
  onSelect: (bot: BotView) => void
  onNew: () => void
  /** Bumped by the host after a create/delete/rename to reload at once. */
  refreshSignal?: number
  /** Called with every loaded list (the host finds the selected Bot in it). */
  onLoaded?: (bots: BotView[]) => void
}

function Row({ bot, selected, onSelect }: { bot: BotView; selected: boolean; onSelect: (bot: BotView) => void }) {
  const line = botTeamLine(bot.team)
  return (
    <li>
      <button
        type="button"
        onClick={() => onSelect(bot)}
        aria-current={selected ? 'page' : undefined}
        className={cn(
          'flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left transition',
          selected ? 'bg-[color:var(--item-active)] text-foreground' : 'text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground',
        )}
        data-testid={`bot-row-${bot.id}`}
      >
        <BotDot bot={bot} />
        <span className="min-w-0 flex-1">
          <span className="block truncate text-[13px] font-medium text-foreground">{bot.name}</span>
          {line && <span className="block truncate text-[11px] text-muted-foreground" data-testid={`bot-team-line-${bot.id}`}>{line}</span>}
        </span>
        {bot.scope === 'team' && <span className="shrink-0 rounded-full border border-border px-1.5 text-[10px] text-muted-foreground">Team</span>}
      </button>
    </li>
  )
}

/** The list of Bots with a status dot each; polls while the page is visible. */
export default function BotRoster({ selectedId, onSelect, onNew, refreshSignal = 0, onLoaded }: BotRosterProps) {
  const [bots, setBots] = useState<BotView[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const load = useCallback(async () => {
    try {
      const next = await listBots()
      setBots(next)
      setError(null)
      onLoaded?.(next)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }, [onLoaded])

  useEffect(() => { void load() }, [load, refreshSignal])
  useEffect(() => {
    const timer = window.setInterval(() => { if (!document.hidden) void load() }, BOT_ROSTER_POLL_MS)
    return () => window.clearInterval(timer)
  }, [load])

  const pinned = (bots ?? []).filter(b => b.pinned)
  const rest = (bots ?? []).filter(b => !b.pinned)
  return (
    <aside className="flex h-full w-64 shrink-0 flex-col border-r border-border bg-[var(--sidebar-background,var(--background))]" aria-label="Bots">
      <div className="flex h-12 shrink-0 items-center gap-2 border-b border-border px-3">
        <h2 className="flex-1 text-sm font-semibold text-foreground">Bots</h2>
        <Button size="sm" variant="outline" onClick={onNew}><Plus className="size-3.5" aria-hidden /> New Bot</Button>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto p-2">
        {error && (
          <div className="mb-2 flex items-center gap-2 rounded-lg bg-destructive/10 px-2 py-1.5 text-xs text-destructive" role="alert">
            <AlertCircle className="size-3.5 shrink-0" aria-hidden />
            <span className="min-w-0 flex-1 truncate">{error}</span>
            <Button size="sm" variant="ghost" className="h-6 px-2" onClick={() => { void load() }}><RotateCcw className="size-3" aria-hidden /> Retry</Button>
          </div>
        )}
        {bots !== null && bots.length === 0 && !error && (
          <p className="px-2 py-6 text-center text-xs text-muted-foreground" data-testid="bots-empty">{BOT_ROSTER_EMPTY}</p>
        )}
        {pinned.length > 0 && (
          <section aria-label="Pinned" className="mb-2">
            <h3 className="px-2 pb-1 text-[10px] font-medium tracking-wide text-muted-foreground uppercase">Pinned</h3>
            <ul className="space-y-0.5">{pinned.map(b => <Row key={b.id} bot={b} selected={b.id === selectedId} onSelect={onSelect} />)}</ul>
          </section>
        )}
        {rest.length > 0 && (
          <section aria-label="All Bots">
            {pinned.length > 0 && <h3 className="px-2 pb-1 text-[10px] font-medium tracking-wide text-muted-foreground uppercase">Bots</h3>}
            <ul className="space-y-0.5">{rest.map(b => <Row key={b.id} bot={b} selected={b.id === selectedId} onSelect={onSelect} />)}</ul>
          </section>
        )}
      </div>
    </aside>
  )
}
