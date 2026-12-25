import { useState } from 'react'
import { AlertCircle, Check, Loader2, X } from 'lucide-react'

import { decideBotProposal, type BotProposal, type BotTeamView } from '@/api/bots'
import { fmtTokens } from '@/agents/format'
import type { AgentRunView } from '@/agents/types'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { BOT_LEAD_LABEL } from './agentView'

export const BOT_TEAM_EMPTY = 'Only the Employee so far; it will suggest specialists as your requests grow.'

export interface BotTeamPanelProps {
  botId: string
  run: AgentRunView | null
  proposals: BotProposal[]
  /** Selects the role's transcript tab. */
  onOpenRole: (roleId: string) => void
  /** Prefills the Employee composer. */
  onEditInChat: (text: string) => void
  /** The team view after a proposal decision. */
  onTeamView: (view: BotTeamView) => void
}

function ToolGroups({ groups }: { groups?: string[] }) {
  if (!groups?.length) return null
  return (
    <span className="flex flex-wrap gap-1" aria-label="Tool groups">
      {groups.map(g => <span key={g} className="rounded-full bg-muted px-1.5 text-[10px] text-muted-foreground">{g}</span>)}
    </span>
  )
}

function ProposalRow({ p, busy, onDecide }: { p: BotProposal; busy: boolean; onDecide: (d: 'approve' | 'reject') => void }) {
  return (
    <li className="space-y-1.5 rounded-lg border border-[color:var(--warning)]/40 bg-[color:var(--warning)]/10 p-3" data-testid={`bot-proposal-${p.id}`}>
      <p className="text-[11px] font-medium text-muted-foreground">Suggested specialist</p>
      <p className="text-sm font-medium text-foreground">{p.role.name}</p>
      {p.role.description && <p className="text-xs text-muted-foreground">{p.role.description}</p>}
      <ToolGroups groups={p.role.toolGroups} />
      <div className="flex gap-2 pt-1">
        <Button size="sm" onClick={() => onDecide('approve')} disabled={busy}>
          {busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Check className="size-3.5" aria-hidden />} Approve
        </Button>
        <Button size="sm" variant="ghost" onClick={() => onDecide('reject')} disabled={busy}><X className="size-3.5" aria-hidden /> Skip</Button>
      </div>
    </li>
  )
}

/** The Employee and its specialists: status, turns, tokens, conversation, edit. */
export default function BotTeamPanel({ botId, run, proposals, onOpenRole, onEditInChat, onTeamView }: BotTeamPanelProps) {
  const [deciding, setDeciding] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const roles = run?.pack.roles ?? []
  const pending = proposals.filter(p => p.status === 'pending')
  const proposalRole = (id: string) => proposals.find(p => p.role.id === id)?.role

  const decide = async (p: BotProposal, decision: 'approve' | 'reject') => {
    setDeciding(p.id)
    setError(null)
    try {
      onTeamView(await decideBotProposal(botId, p.id, decision))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setDeciding(null)
    }
  }

  return (
    <div className="h-full space-y-3 overflow-y-auto p-3 text-xs" data-testid="bot-team-panel">
      {error && <p className="flex items-center gap-1.5 text-destructive" role="alert"><AlertCircle className="size-3.5" aria-hidden /> {error}</p>}
      {pending.length > 0 && (
        <ul className="space-y-2" aria-label="Suggested specialists">
          {pending.map(p => <ProposalRow key={p.id} p={p} busy={deciding === p.id} onDecide={d => { void decide(p, d) }} />)}
        </ul>
      )}
      <ul className="divide-y divide-border rounded-lg border border-border" aria-label="Team">
        <li className="flex items-center gap-2 px-3 py-2" data-testid="bot-team-lead">
          <span className="size-1.5 rounded-full bg-[color:var(--success)]" aria-hidden />
          <span className="flex-1 font-medium text-foreground">{BOT_LEAD_LABEL}</span>
          <span className="text-[11px] text-muted-foreground">You talk to the {BOT_LEAD_LABEL}; it talks to the team.</span>
        </li>
        {roles.map(r => {
          const st = run?.roles[r.id]
          const running = st?.status === 'running'
          const groups = proposalRole(r.id)?.toolGroups
          return (
            <li key={r.id} className="space-y-1 px-3 py-2" data-testid={`bot-team-role-${r.id}`}>
              <div className="flex items-center gap-2">
                <span className={cn('size-1.5 rounded-full', running ? 'animate-pulse bg-primary' : 'bg-muted-foreground/40')} aria-hidden />
                <span className="flex-1 font-medium text-foreground">{r.name}</span>
                <span className="text-[11px] text-muted-foreground" data-testid={`bot-team-role-status-${r.id}`}>
                  {running ? 'running' : 'idle'} · {st?.turns ?? 0} turn{st?.turns === 1 ? '' : 's'} · {fmtTokens((st?.usage.inputTokens ?? 0) + (st?.usage.outputTokens ?? 0))} tok
                </span>
              </div>
              {r.description && <p className="text-muted-foreground">{r.description}</p>}
              <ToolGroups groups={groups} />
              <div className="flex gap-1">
                <Button size="sm" variant="ghost" className="h-6 px-2 text-[11px]" disabled={!st?.sessionId} onClick={() => onOpenRole(r.id)}>Open conversation</Button>
                <Button size="sm" variant="ghost" className="h-6 px-2 text-[11px]" onClick={() => onEditInChat(`Please update the ${r.name}: `)}>Edit in chat</Button>
              </div>
            </li>
          )
        })}
      </ul>
      {roles.length === 0 && <p className="px-1 text-muted-foreground" data-testid="bot-team-empty">{BOT_TEAM_EMPTY}</p>}
    </div>
  )
}
