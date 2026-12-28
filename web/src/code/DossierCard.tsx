import { useState } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { ChevronDown, ChevronRight, ExternalLink, FileText, FolderGit2, PanelRight } from 'lucide-react'

import type { CodeProcessDossier } from '@/api/code'
import { fmtElapsed, fmtTokens } from '@/agents/format'
import { markdownComponents } from '@/components/chat/markdownComponents'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { safeHttpUrl } from './safeUrl'

/** Lead time of a delivery: "<1 min", "N min", "Hh Mm". */
export const fmtLead = (seconds: number): string => fmtElapsed(seconds)

export interface DossierCardProps {
  dossier: CodeProcessDossier
  /** The session has no project: delivered in the sandbox, Publish applies. */
  standalone: boolean
  /**
   * A short card (chat, earlier runs, last delivery): headline, figures and
   * the work done as one line per item, no details.
   */
  compact?: boolean
  /** Compact cards: opens the full Dossier (the Process tab). */
  onShowDetails?: () => void
  /** Opens a document in the Files tab (unset: chips are disabled). */
  onOpenFile?: (path: string) => void
  /** Standalone only: opens the Publish to GitHub dialog. */
  onPublish?: () => void
  /** Why Publish is unavailable right now. */
  publishBlocked?: string
}

/** Items listed in a compact card before "+N more". */
const COMPACT_ITEMS = 5

type DossierItem = NonNullable<CodeProcessDossier['items']>[number]

function Section({ title, children, testId }: { title: string; children: React.ReactNode; testId?: string }) {
  return (
    <section className="space-y-2 border-t border-[color:var(--border-soft)] pt-3" data-testid={testId}>
      <h3 className="text-[11px] font-medium tracking-wide text-muted-foreground uppercase">{title}</h3>
      {children}
    </section>
  )
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0 rounded-md bg-muted/50 px-2.5 py-1.5">
      <div className="text-[10px] tracking-wide text-muted-foreground uppercase">{label}</div>
      <div className="truncate text-sm font-medium text-foreground" title={value}>{value}</div>
    </div>
  )
}

function Markdown({ text, className }: { text: string; className?: string }) {
  return (
    <div className={cn('markdown-body text-xs [&_p]:my-1 [&_ul]:my-1', className)}>
      <ReactMarkdown remarkPlugins={[remarkGfm]} components={markdownComponents}>{text}</ReactMarkdown>
    </div>
  )
}

function Verdict({ verdict }: { verdict: string }) {
  const ok = verdict === 'approved'
  return (
    <span className={cn('shrink-0 rounded-full px-1.5 py-0.5 text-[10px]', ok ? 'bg-[color:var(--success)]/15 text-[color:var(--success)]' : 'bg-muted text-foreground')}>
      {verdict.replace(/_/g, ' ')}
    </span>
  )
}

/** One done item: a single line; the report summary expands on click. */
function ItemRow({ it, expandable }: { it: DossierItem; expandable: boolean }) {
  const [open, setOpen] = useState(false)
  const canOpen = expandable && !!it.summary
  const Chevron = open ? ChevronDown : ChevronRight
  return (
    <li className="rounded-md hover:bg-muted/40">
      <button
        type="button"
        disabled={!canOpen}
        aria-expanded={canOpen ? open : undefined}
        onClick={() => setOpen(o => !o)}
        className="flex w-full min-w-0 items-center gap-2 px-1.5 py-1 text-left disabled:cursor-default"
      >
        {canOpen ? <Chevron className="size-3 shrink-0 text-muted-foreground" aria-hidden /> : <span className="size-3 shrink-0" />}
        <span className="w-20 shrink-0 truncate text-[11px] text-muted-foreground" title={it.kindLabel}>{it.kindLabel}</span>
        <span className="min-w-0 flex-1 truncate text-foreground" title={it.title}>{it.title}</span>
        {!!it.loops && <span className="shrink-0 text-[11px] text-muted-foreground">{it.loops} review loop{it.loops === 1 ? '' : 's'}</span>}
        {it.verdict && <Verdict verdict={it.verdict} />}
        {it.ownerName && <span className="hidden w-28 shrink-0 truncate text-right text-[11px] text-muted-foreground sm:block" title={it.ownerName}>{it.ownerName}</span>}
      </button>
      {open && it.summary && (
        <div className="pb-2 pl-7 pr-2 text-muted-foreground">
          <span className="mr-1 font-mono text-[10px]">{it.id}</span>
          <Markdown text={it.summary} />
        </div>
      )}
    </li>
  )
}

/** The Delivery Dossier of a delivered Factory run. */
export default function DossierCard({ dossier: d, standalone, compact, onShowDetails, onOpenFile, onPublish, publishBlocked }: DossierCardProps) {
  const prUrl = d.outcome === 'pull_request' ? safeHttpUrl(d.prUrl) : undefined
  const items = d.items ?? []
  const gates = d.gates ?? []
  const roles = d.roles ?? []
  const docs = d.documents ?? []
  const counters = [
    d.cancelled ? `${d.cancelled} cancelled` : '',
    d.refusals ? `${d.refusals} refusals` : '',
    d.recoveries ? `${d.recoveries} recoveries` : '',
    d.interrupts ? `${d.interrupts} interrupts` : '',
  ].filter(Boolean)
  const tokens = (u: { inputTokens: number; outputTokens: number }) => fmtTokens(u.inputTokens + u.outputTokens)
  const shown = compact ? items.slice(0, COMPACT_ITEMS) : items
  const more = items.length - shown.length + (d.itemsOmitted ?? 0)
  return (
    <section aria-label="Delivery Dossier" data-testid="dossier-card" className="space-y-3 rounded-lg border border-border bg-card p-4 text-xs">
      <header className="space-y-2">
        <div className="flex flex-wrap items-center gap-2">
          <FileText className="size-4 text-muted-foreground" aria-hidden />
          <span className="text-sm font-medium text-foreground">Delivery Dossier{d.delivery > 1 ? ` · delivery ${d.delivery}` : ''}</span>
          <span className="rounded-full bg-[color:var(--success)]/15 px-2 py-0.5 text-[11px] text-[color:var(--success)]" data-testid="dossier-headline">
            {prUrl ? (
              <a href={prUrl} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 hover:underline" data-testid="dossier-pr-link">
                Pull request <ExternalLink className="size-3" aria-hidden />
              </a>
            ) : d.outcome === 'in_place' && standalone ? 'Delivered in the sandbox' : 'Delivered'}
          </span>
          <div className="flex-1" />
          {compact && onShowDetails && (
            <Button size="sm" variant="ghost" onClick={onShowDetails} data-testid="dossier-details">
              <PanelRight className="size-3.5" aria-hidden /> Full dossier
            </Button>
          )}
          {standalone && onPublish && (
            <span title={publishBlocked || undefined}>
              <Button size="sm" variant="outline" onClick={onPublish} disabled={!!publishBlocked} data-testid="dossier-publish">
                <FolderGit2 className="size-3.5" aria-hidden /> Publish to GitHub
              </Button>
            </span>
          )}
        </div>
        <div className="grid grid-cols-2 gap-2 sm:grid-cols-4" data-testid="dossier-stats">
          <Stat label="Lead time" value={fmtLead(d.leadSeconds)} />
          <Stat label="Tokens in / out" value={`${fmtTokens(d.usage.inputTokens)} / ${fmtTokens(d.usage.outputTokens)}`} />
          <Stat label="Items done" value={String(items.length + (d.itemsOmitted ?? 0))} />
          <Stat label="Risk" value={d.risk ?? '—'} />
        </div>
        {d.summary && (compact
          ? <p className="line-clamp-2 whitespace-pre-line text-muted-foreground" data-testid="dossier-summary">{d.summary}</p>
          : <Markdown text={d.summary} className="text-foreground" />)}
      </header>

      {shown.length > 0 && (
        <Section title="What was done" testId="dossier-items">
          <ul className="-mx-1.5">
            {shown.map(it => <ItemRow key={it.id} it={it} expandable={!compact} />)}
          </ul>
          {more > 0 && (
            <p className="text-muted-foreground">
              {compact && onShowDetails
                ? <button type="button" className="hover:text-foreground hover:underline" onClick={onShowDetails}>+{more} more in the full dossier</button>
                : `… and ${more} earlier items`}
            </p>
          )}
        </Section>
      )}

      {!compact && gates.length > 0 && (
        <Section title="Approvals" testId="dossier-approvals">
          <ul className="space-y-1">
            {gates.map(g => (
              <li key={g.id} className="flex gap-2 text-foreground">
                <span className="font-mono text-[10px] text-muted-foreground">{g.id}</span>
                <span>{g.kindLabel} · {g.status === 'approved' ? 'approved' : `changes requested${g.feedback ? `: ${g.feedback}` : ''}`}</span>
              </li>
            ))}
          </ul>
        </Section>
      )}

      {!compact && (
        <Section title="Team" testId="dossier-team">
          <table className="w-full text-left">
            <thead className="text-[10px] text-muted-foreground uppercase">
              <tr><th className="py-1 font-medium">Agent</th><th className="py-1 text-right font-medium">Turns</th><th className="py-1 text-right font-medium">Tokens</th></tr>
            </thead>
            <tbody className="text-foreground">
              <tr className="border-t border-[color:var(--border-soft)]">
                <td className="py-1">Orchestrator</td><td className="py-1 text-right">{d.orchestrator.turns}</td><td className="py-1 text-right">{tokens(d.orchestrator.usage)}</td>
              </tr>
              {roles.map(r => (
                <tr key={r.role} className="border-t border-[color:var(--border-soft)]">
                  <td className="py-1">{r.name}</td><td className="py-1 text-right">{r.turns}</td><td className="py-1 text-right">{tokens(r.usage)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </Section>
      )}

      {!compact && docs.length > 0 && (
        <Section title="Documents">
          <div className="flex flex-wrap gap-1.5">
            {docs.map(p => (
              <button
                key={p}
                type="button"
                title={p}
                disabled={!onOpenFile}
                onClick={() => onOpenFile?.(p)}
                className="inline-flex max-w-full items-center gap-1 truncate rounded-md border border-[color:var(--border-soft)] px-2 py-1 font-mono text-[11px] text-foreground hover:bg-muted disabled:cursor-default disabled:opacity-60"
              >
                <FileText className="size-3 shrink-0" aria-hidden /> {p.split('/').pop()}
              </button>
            ))}
          </div>
        </Section>
      )}

      {!compact && counters.length > 0 && <p className="border-t border-[color:var(--border-soft)] pt-3 text-muted-foreground">{counters.join(' · ')}</p>}
    </section>
  )
}
