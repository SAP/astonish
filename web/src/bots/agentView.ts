import type { BotTeamView } from '@/api/bots'
import type { AgentRunView } from '@/agents/types'
import { fromCodeRun } from '@/code/agentView'

/** Name of a Bot's lead agent. */
export const BOT_LEAD_LABEL = 'Employee'

/** The Bot team's current run as the shared agent-team view (null without a run). */
export function fromBotTeam(view: BotTeamView | null | undefined): AgentRunView | null {
  // A Bot run has the same JSON shape as a Code Cloud process run.
  return view?.run ? fromCodeRun(view.run) : null
}

/** Open (not done, not cancelled) items of a run. */
export function openItemCount(run: AgentRunView | null): number {
  return run ? run.items.filter(it => it.status !== 'done' && it.status !== 'cancelled').length : 0
}

/** Right-panel tabs of the Bot workspace. */
export const BotPanelTab = { Activity: 'activity', Team: 'team', Files: 'files', Computer: 'computer', Routines: 'routines', Identity: 'identity' } as const
// eslint-disable-next-line no-redeclare -- const + type pair (same pattern as api/code.ts)
export type BotPanelTab = typeof BotPanelTab[keyof typeof BotPanelTab]
