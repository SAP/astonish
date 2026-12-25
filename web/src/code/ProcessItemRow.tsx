import type { CodeProcessItem, CodeProcessPack } from '@/api/code'
import ActivityItemRow from '@/agents/ActivityItemRow'
import type { AgentItemInterrupt } from '@/agents/types'
import { CODE_LEAD_LABEL } from './agentView'

export interface ProcessItemRowProps {
  item: CodeProcessItem
  pack: CodeProcessPack
  /** Set when a server restart cut off the item's current handoff (its next attempt). */
  restartedAttempt?: number
  /** The Orchestrator redirected the item's handoff, or is stopping it. */
  interrupt?: AgentItemInterrupt
  /** The id of the pending approval gate on this item's document, if any. */
  awaitingApproval?: string
  /** Opens a document in the Files tab (only when the container runs). */
  onOpenFile?: (path: string) => void
}

/** One work item (the shared ActivityItemRow, led by the Orchestrator). */
export default function ProcessItemRow(props: ProcessItemRowProps) {
  return <ActivityItemRow {...props} leadLabel={CODE_LEAD_LABEL} />
}
