import type { CodeProcessRun } from '@/api/code'
import AgentTabs, { LEAD_TAB } from '@/agents/AgentTabs'
import { tabRolesFromRun } from '@/agents/types'
import { CODE_LEAD_LABEL } from './agentView'

/** The Orchestrator tab id (the main session). Role tabs use the role id. */
export const ORCHESTRATOR_TAB = LEAD_TAB

export interface RoleSelectorProps {
  run: CodeProcessRun
  /** Selected role id, or ORCHESTRATOR_TAB. */
  selected: string
  onSelect: (roleId: string) => void
}

/**
 * Switches the transcript between the Orchestrator and each role of the
 * run's pack, in pack order. Roles without a session yet are disabled.
 */
export default function RoleSelector({ run, selected, onSelect }: RoleSelectorProps) {
  return <AgentTabs leadLabel={CODE_LEAD_LABEL} leadId={ORCHESTRATOR_TAB} roles={tabRolesFromRun(run)} selected={selected} onSelect={onSelect} />
}
