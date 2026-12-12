import { botNeutralTerminalLabel, type BotRunStates } from '@/api/botRunState'

// Product state only: no assistant avatar, markdown, raw report or retry action.
// The canonical server-built explanation is shown so a run never ends silently.
export default function BotTerminalStatus({ states }: { states: BotRunStates }) {
  const outcomes = Object.values(states).filter(state => botNeutralTerminalLabel(state))
  if (!outcomes.length) return null
  return <div role="status" aria-live="polite" className="text-sm text-muted-foreground">
    {outcomes.map(state => <div key={state.run_id} data-bot-terminal-run={state.run_id}>
      <div>{botNeutralTerminalLabel(state)}</div>
      {state.terminal_message && <div data-bot-terminal-message className="mt-1 whitespace-pre-wrap text-foreground">{state.terminal_message}</div>}
    </div>)}
  </div>
}
