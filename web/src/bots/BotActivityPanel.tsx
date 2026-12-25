import { useState } from 'react'
import { Loader2 } from 'lucide-react'

import { continueBotTeam, type BotTeamView } from '@/api/bots'
import ActivityBoard from '@/agents/ActivityBoard'
import RunStatusBar from '@/agents/RunStatusBar'
import TeamStrip from '@/agents/TeamStrip'
import { AgentRunStatus, type AgentRunView } from '@/agents/types'
import { Button } from '@/components/ui/button'
import { BOT_LEAD_LABEL } from './agentView'

export interface BotActivityPanelProps {
  botId: string
  botName: string
  run: AgentRunView | null
  loading: boolean
  error: string | null
  onRetry: () => void
  onTeamView: (view: BotTeamView) => void
  /** Opens a specialist's conversation tab. */
  onOpenRole?: (roleId: string) => void
}

/** The Bot's board (kit ActivityBoard + RunStatusBar) with Continue on an interrupted run. */
export default function BotActivityPanel({ botId, botName, run, loading, error, onRetry, onTeamView, onOpenRole }: BotActivityPanelProps) {
  const [continuing, setContinuing] = useState(false)
  const [continueError, setContinueError] = useState<string | null>(null)
  const onContinue = async () => {
    setContinuing(true)
    setContinueError(null)
    try {
      onTeamView(await continueBotTeam(botId))
    } catch (err) {
      setContinueError(err instanceof Error ? err.message : String(err))
    } finally {
      setContinuing(false)
    }
  }
  const empty = <p className="py-6 text-center text-muted-foreground" data-testid="bot-activity-empty">Nothing in progress. Ask {botName} for something.</p>
  return (
    <div className="h-full space-y-3 overflow-y-auto p-3 text-xs" data-testid="bot-activity">
      <ActivityBoard
        run={run}
        loading={loading}
        error={error}
        onRetry={onRetry}
        leadLabel={BOT_LEAD_LABEL}
        emptyState={empty}
        header={run ? (
          <>
            <RunStatusBar run={run} leadLabel={BOT_LEAD_LABEL} />
            {run.pack.roles.length > 0 && <TeamStrip run={run} onOpenRole={onOpenRole} />}
          </>
        ) : undefined}
        interruptActions={run?.status === AgentRunStatus.Interrupted ? (
          <Button size="sm" variant="outline" className="h-7" onClick={() => { void onContinue() }} disabled={continuing}>
            {continuing && <Loader2 className="size-3.5 animate-spin" aria-hidden />} Continue
          </Button>
        ) : undefined}
      />
      {continueError && <p className="text-destructive" role="alert">{continueError}</p>}
    </div>
  )
}
