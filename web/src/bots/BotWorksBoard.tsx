import { useState, type ReactNode } from 'react'
import { ChevronDown, ChevronRight, Loader2, MessageSquare, Trash2 } from 'lucide-react'

import { deleteBotWork, type BotTeamView } from '@/api/bots'
import ActivityBoard from '@/agents/ActivityBoard'
import ActivityItemRow from '@/agents/ActivityItemRow'
import { AgentExternalKind, AgentWorkStatus, groupWorks, roleName, type AgentItemView, type AgentRunView, type AgentWorkGroup, type AgentWorkView } from '@/agents/types'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

/** How many finished Code Cloud requests are shown before "Earlier". */
export const BOT_CODE_RECENT = 3

/** How many done works are shown per page. */
export const BOT_DONE_WORKS_PAGE = 10

export interface BotWorksBoardProps {
  botId: string
  run: AgentRunView
  leadLabel: string
  /** Shown when the run has no items. */
  emptyState: ReactNode
  onTeamView: (view: BotTeamView) => void
  /** Opens a specialist's conversation for one work. */
  onOpenWorkRole?: (roleId: string, work: string) => void
}

function WorkCard({ botId, run, group, leadLabel, onTeamView, onOpenWorkRole, defaultOpen }: {
  botId: string
  run: AgentRunView
  group: AgentWorkGroup
  leadLabel: string
  onTeamView: (view: BotTeamView) => void
  onOpenWorkRole?: (roleId: string, work: string) => void
  defaultOpen: boolean
}) {
  const [open, setOpen] = useState(defaultOpen)
  const [confirming, setConfirming] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const work: AgentWorkView | null = group.work
  const id = work?.id ?? 'general'
  const done = work?.status === AgentWorkStatus.Done
  const handoffs = work ? run.handoffs.filter(h => h.work === work.id) : run.handoffs.filter(h => !h.work)

  const remove = async () => {
    if (!work) return
    setBusy(true)
    setError(null)
    try {
      onTeamView(await deleteBotWork(botId, work.id))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }

  return (
    <section className="rounded-lg border border-border" data-testid={work ? `bot-work-${work.id}` : 'bot-work-general'} aria-label={work ? work.title : 'General'}>
      <div className="flex items-center gap-2 px-3 py-2">
        <button type="button" onClick={() => setOpen(o => !o)} aria-expanded={open} className="flex min-w-0 flex-1 items-center gap-2 text-left">
          {open ? <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" aria-hidden /> : <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />}
          <span className="min-w-0 truncate font-medium text-foreground">{work ? work.title : 'General'}</span>
          {work && <span className="shrink-0 font-mono text-[10px] text-muted-foreground">{work.id}</span>}
        </button>
        {work && (
          <span className={cn('shrink-0 rounded-full px-2 py-0.5 text-[10px] font-medium', done ? 'bg-muted text-muted-foreground' : 'bg-primary/10 text-primary')}>
            {done ? 'Done' : 'Active'}
          </span>
        )}
        {work && <span className="shrink-0 text-[11px] text-muted-foreground">{work.done} of {work.total} done</span>}
        {work && !confirming && (
          <Button size="sm" variant="ghost" className="h-6 px-1.5" aria-label={`Delete work ${work.title}`} data-testid={`bot-work-delete-${work.id}`} onClick={() => { setConfirming(true); setError(null) }}>
            <Trash2 className="size-3.5" aria-hidden />
          </Button>
        )}
      </div>
      {work && confirming && (
        <div className="space-y-2 border-t border-border px-3 py-2" data-testid={`bot-work-confirm-${work.id}`}>
          <p className="text-foreground">
            Delete this work? Its {work.total} task{work.total === 1 ? '' : 's'}, the agents&apos; conversations and {run.artifactsDir || 'outputs'}/{work.id}/ are removed for good. Library copies stay.
          </p>
          <div className="flex items-center gap-2">
            <Button size="sm" variant="destructive" className="h-7" disabled={busy} onClick={() => { void remove() }}>
              {busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Trash2 className="size-3.5" aria-hidden />} Delete work
            </Button>
            <Button size="sm" variant="ghost" className="h-7" disabled={busy} onClick={() => { setConfirming(false); setError(null) }}>Cancel</Button>
          </div>
          {error && <p className="text-destructive" role="alert">{error}</p>}
        </div>
      )}
      {open && (
        <div className="space-y-2 border-t border-border px-3 py-2" data-testid={`bot-work-body-${id}`}>
          {work && work.roles.length > 0 && onOpenWorkRole && (
            <div className="flex flex-wrap gap-1.5">
              {work.roles.map(r => (
                <Button key={r} size="sm" variant="outline" className="h-6 px-2 text-[11px]" onClick={() => onOpenWorkRole(r, work.id)}>
                  <MessageSquare className="size-3" aria-hidden /> Open {roleName(run.pack, r)} conversation
                </Button>
              ))}
            </div>
          )}
          <ActivityBoard run={{ ...run, items: group.items, handoffs }} leadLabel={leadLabel} emptyState={null} hideInterrupted />
        </div>
      )}
    </section>
  )
}

const closed = (it: AgentItemView) => it.status === 'done' || it.status === 'cancelled'

/** The Bot's Code Cloud requests, open ones first, then newest; older finished ones fold. */
function CodeRequests({ run, leadLabel }: { run: AgentRunView; leadLabel: string }) {
  const [earlier, setEarlier] = useState(false)
  const all = run.items.filter(it => it.external?.type === AgentExternalKind.Code)
  if (all.length === 0) return null
  const newest = [...all].reverse()
  const open = newest.filter(it => !closed(it))
  const finished = newest.filter(closed)
  const recent = finished.slice(0, BOT_CODE_RECENT)
  const older = finished.slice(BOT_CODE_RECENT)
  const row = (it: AgentItemView) => <ActivityItemRow key={it.id} item={it} pack={run.pack} leadLabel={leadLabel} />
  return (
    <section className="rounded-lg border border-border px-3 py-2" data-testid="bot-code-requests" aria-label="Code Cloud">
      <h3 className="text-[10px] font-medium tracking-wide text-muted-foreground uppercase">Code Cloud</h3>
      <ul className="divide-y divide-[color:var(--border-soft)]">
        {open.map(row)}
        {recent.map(row)}
      </ul>
      {older.length > 0 && (
        <>
          <button type="button" onClick={() => setEarlier(o => !o)} aria-expanded={earlier} className="mt-1 inline-flex items-center gap-1 text-[10px] font-medium text-muted-foreground hover:text-foreground" data-testid="bot-code-requests-earlier">
            {earlier ? <ChevronDown className="size-3" aria-hidden /> : <ChevronRight className="size-3" aria-hidden />}
            Earlier ({older.length})
          </button>
          {earlier && <ul className="divide-y divide-[color:var(--border-soft)]">{older.map(row)}</ul>}
        </>
      )}
    </section>
  )
}

/**
 * A Bot's tasks grouped by work: active works first (expanded), finished works
 * folded under "Done" with paging, tasks without a work last under General.
 * Code Cloud requests are also listed on top, so their state is seen at once.
 */
export default function BotWorksBoard({ botId, run, leadLabel, emptyState, onTeamView, onOpenWorkRole }: BotWorksBoardProps) {
  const [doneOpen, setDoneOpen] = useState(false)
  const [shown, setShown] = useState(BOT_DONE_WORKS_PAGE)
  const [pageBot, setPageBot] = useState(botId)
  if (pageBot !== botId) { setPageBot(botId); setShown(BOT_DONE_WORKS_PAGE); setDoneOpen(false) }

  if (run.items.length === 0) return <>{emptyState}</>
  const groups = groupWorks(run)
  const active = groups.filter(g => g.work && g.work.status !== AgentWorkStatus.Done)
  const done = groups.filter(g => g.work && g.work.status === AgentWorkStatus.Done)
  const general = groups.find(g => !g.work)
  const card = (g: AgentWorkGroup, defaultOpen: boolean) => (
    <WorkCard key={g.work?.id ?? 'general'} botId={botId} run={run} group={g} leadLabel={leadLabel} onTeamView={onTeamView} onOpenWorkRole={onOpenWorkRole} defaultOpen={defaultOpen} />
  )
  return (
    <div className="space-y-2" data-testid="bot-works">
      <CodeRequests run={run} leadLabel={leadLabel} />
      {active.map(g => card(g, true))}
      {done.length > 0 && (
        <section aria-label="Done works" data-testid="bot-works-done">
          <button type="button" onClick={() => setDoneOpen(o => !o)} aria-expanded={doneOpen} className="mb-1 inline-flex items-center gap-1 text-[10px] font-medium tracking-wide text-muted-foreground uppercase hover:text-foreground">
            {doneOpen ? <ChevronDown className="size-3" aria-hidden /> : <ChevronRight className="size-3" aria-hidden />}
            Done ({done.length})
          </button>
          {doneOpen && (
            <div className="space-y-2">
              {done.slice(0, shown).map(g => card(g, false))}
              {done.length > shown && (
                <Button size="sm" variant="ghost" className="h-7" data-testid="bot-works-more" onClick={() => setShown(n => n + BOT_DONE_WORKS_PAGE)}>
                  Show {Math.min(BOT_DONE_WORKS_PAGE, done.length - shown)} more
                </Button>
              )}
            </div>
          )}
        </section>
      )}
      {general && card(general, active.length === 0 && done.length === 0)}
    </div>
  )
}
