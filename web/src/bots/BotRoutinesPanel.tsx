import { useCallback, useEffect, useState } from 'react'
import { AlertCircle, FlaskConical, Loader2, Pause, Play, RotateCcw, Trash2 } from 'lucide-react'

import { deleteBotRoutine, listBotRoutines, pauseBotRoutine, resumeBotRoutine, setBotRoutineNotify, testBotRoutine, type BotRoutine } from '@/api/bots'
import { listLinkedChannels } from '@/api/channelLink'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

export interface BotRoutinesPanelProps {
  botId: string
  botName: string
  visible: boolean
  refreshSignal?: number
}

function fmtTime(iso?: string): string {
  if (!iso) return '—'
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString()
}

type Busy = { id: string; action: 'test' | 'pause' | 'resume' | 'notify' | 'delete' } | null

const CHANNEL_LABEL: Record<string, string> = { telegram: 'Telegram', slack: 'Slack', email: 'Email' }
const channelLabel = (c: string) => CHANNEL_LABEL[c] ?? c

/** Where a routine's result goes, in plain words. */
function routineTargetText(r: BotRoutine, botName: string): string {
  if (!r.notify) return `Results: this conversation with ${botName}`
  const chans = r.notifyChannels.length ? r.notifyChannels.map(channelLabel).join(', ') : 'your linked channels'
  return `Results: this conversation and ${chans}`
}

/** The Bot's routines: plain-words When, next run, Pause/Resume, Test, Delete, Run history. */
export default function BotRoutinesPanel({ botId, botName, visible, refreshSignal = 0 }: BotRoutinesPanelProps) {
  const [routines, setRoutines] = useState<BotRoutine[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState<Busy>(null)
  const [linked, setLinked] = useState<string[]>([])
  const [confirming, setConfirming] = useState<string | null>(null)
  useEffect(() => {
    if (!visible) return
    listLinkedChannels()
      .then(cs => setLinked([...new Set(cs.filter(c => c.enabled && c.verified).map(c => c.channel_type))]))
      .catch(() => setLinked([]))
  }, [visible])

  const load = useCallback(async () => {
    try {
      setRoutines(await listBotRoutines(botId))
      setError(null)
    } catch (err) {
      setRoutines(null)
      setError(err instanceof Error ? err.message : String(err))
    }
  }, [botId])
  useEffect(() => { if (visible) void load() }, [visible, load, refreshSignal])

  const act = async (r: BotRoutine, action: 'test' | 'pause' | 'resume' | 'notify', notify?: { on: boolean; channels: string[] }) => {
    setBusy({ id: r.id, action })
    setError(null)
    try {
      const next = action === 'notify'
        ? await setBotRoutineNotify(botId, r.id, notify!.on, notify!.channels)
        : await (action === 'test' ? testBotRoutine : action === 'pause' ? pauseBotRoutine : resumeBotRoutine)(botId, r.id)
      setRoutines(prev => (prev ?? []).map(x => (x.id === next.id ? next : x)))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(null)
    }
  }

  const remove = async (r: BotRoutine) => {
    setBusy({ id: r.id, action: 'delete' })
    setError(null)
    try {
      await deleteBotRoutine(botId, r.id)
      setConfirming(null)
      setRoutines(prev => (prev ?? []).filter(x => x.id !== r.id))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(null)
    }
  }

  if (!routines && error) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 px-6 text-center" role="alert">
        <AlertCircle className="size-5 text-destructive" aria-hidden />
        <p className="text-xs text-destructive">{error}</p>
        <Button size="sm" variant="outline" onClick={() => { void load() }}><RotateCcw className="size-3.5" aria-hidden /> Retry</Button>
      </div>
    )
  }
  if (!routines) return <div className="flex justify-center py-10"><Loader2 className="size-4 animate-spin text-primary" aria-label="Loading routines" /></div>
  if (routines.length === 0) {
    return <p className="p-4 text-center text-xs text-muted-foreground" data-testid="bot-routines-empty">No routines. Ask {botName} to do something on a schedule.</p>
  }
  return (
    <div className="h-full space-y-3 overflow-y-auto p-3 text-xs" data-testid="bot-routines">
      {error && <p className="text-destructive" role="alert">{error}</p>}
      {routines.map(r => {
        const isBusy = busy?.id === r.id
        return (
          <section key={r.id} className="space-y-2 rounded-lg border border-border p-3" aria-label={r.name} data-testid={`bot-routine-${r.id}`}>
            <div className="flex items-center gap-2">
              <h3 className="min-w-0 flex-1 truncate text-sm font-medium text-foreground">{r.name}</h3>
              {r.paused && <span className="rounded-full border border-border px-1.5 text-[10px] text-muted-foreground">Paused</span>}
            </div>
            <p className="text-foreground">{r.whenText}</p>
            {r.instruction && <p className="text-muted-foreground">{r.instruction}</p>}
            <p className="text-muted-foreground">Next run: {r.paused ? '—' : fmtTime(r.nextRun)}</p>
            <div className="space-y-1 rounded-md bg-muted/40 px-2 py-1.5" data-testid={`bot-routine-delivery-${r.id}`}>
              <p className="text-foreground">{routineTargetText(r, botName)}</p>
              <label className="flex items-center gap-1.5 text-muted-foreground">
                <input
                  type="checkbox"
                  checked={r.notify}
                  disabled={isBusy}
                  onChange={e => { void act(r, 'notify', { on: e.target.checked, channels: r.notifyChannels }) }}
                  aria-label="Also send results to my linked channels"
                />
                Also send to my linked channels
              </label>
              {r.notify && linked.length > 1 && (
                <div className="flex flex-wrap gap-2 pl-5" aria-label="Channels">
                  {linked.map(c => {
                    const on = r.notifyChannels.length === 0 || r.notifyChannels.includes(c)
                    return (
                      <label key={c} className="flex items-center gap-1 text-muted-foreground">
                        <input
                          type="checkbox"
                          checked={on}
                          disabled={isBusy}
                          onChange={() => {
                            const cur = r.notifyChannels.length === 0 ? linked : r.notifyChannels
                            const next = on ? cur.filter(x => x !== c) : [...cur, c]
                            if (next.length === 0) return
                            void act(r, 'notify', { on: true, channels: next.length === linked.length ? [] : next })
                          }}
                        />
                        {channelLabel(c)}
                      </label>
                    )
                  })}
                </div>
              )}
              {r.notify && linked.length === 0 && <p className="pl-5 text-[11px] text-muted-foreground">No linked channel yet: link one in Settings.</p>}
            </div>
            <div className="flex gap-1">
              {r.paused ? (
                <Button size="sm" variant="outline" className="h-7" disabled={isBusy} onClick={() => { void act(r, 'resume') }}><Play className="size-3.5" aria-hidden /> Resume</Button>
              ) : (
                <Button size="sm" variant="outline" className="h-7" disabled={isBusy} onClick={() => { void act(r, 'pause') }}><Pause className="size-3.5" aria-hidden /> Pause</Button>
              )}
              <Button size="sm" variant="ghost" className="h-7" disabled={isBusy} onClick={() => { void act(r, 'test') }}>
                {isBusy && busy?.action === 'test' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <FlaskConical className="size-3.5" aria-hidden />} Test
              </Button>
              <Button
                size="sm"
                variant="ghost"
                className="ml-auto h-7 text-muted-foreground hover:text-destructive"
                disabled={isBusy}
                aria-label={`Delete routine ${r.name}`}
                data-testid={`bot-routine-delete-${r.id}`}
                onClick={() => setConfirming(r.id)}
              >
                <Trash2 className="size-3.5" aria-hidden /> Delete
              </Button>
            </div>
            {confirming === r.id && (
              <div className="space-y-2 rounded-md border border-destructive/40 bg-destructive/5 p-2" data-testid={`bot-routine-confirm-${r.id}`}>
                <p className="text-foreground">Delete this routine? It stops running for good. Past results stay in the conversation.</p>
                <div className="flex gap-1">
                  <Button size="sm" variant="destructive" className="h-7" disabled={isBusy} onClick={() => { void remove(r) }}>
                    {isBusy && busy?.action === 'delete' && <Loader2 className="size-3.5 animate-spin" aria-hidden />} Delete routine
                  </Button>
                  <Button size="sm" variant="ghost" className="h-7" disabled={isBusy} onClick={() => setConfirming(null)}>Cancel</Button>
                </div>
              </div>
            )}
            <div>
              <h4 className="mb-1 text-[10px] font-medium tracking-wide text-muted-foreground uppercase">Run history</h4>
              {r.history.length === 0 ? <p className="text-muted-foreground">Not run yet</p> : (
                <ol className="divide-y divide-border rounded-md border border-border">
                  {r.history.map((h, i) => (
                    <li key={`${h.runAt}-${i}`} className="flex gap-2 px-2 py-1" data-testid="bot-routine-run">
                      <span className="shrink-0 tabular-nums text-muted-foreground">{fmtTime(h.runAt)}</span>
                      <span className={cn('shrink-0 font-medium', h.status === 'failed' || h.status === 'error' ? 'text-destructive' : 'text-foreground')}>{h.status}</span>
                      {h.reason && <span className="min-w-0 truncate text-muted-foreground" title={h.reason}>{h.reason}</span>}
                    </li>
                  ))}
                </ol>
              )}
            </div>
          </section>
        )
      })}
    </div>
  )
}
