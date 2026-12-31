import type { ReactNode } from 'react'
import { User, Users } from 'lucide-react'

import UsagePopover, { type TokenUsage } from './UsagePopover'

export type MemoryScope = 'team' | 'personal'

export interface ChatToolbarProps {
  /** Left side, before the memory toggle (the model picker). */
  model?: ReactNode
  /** Left side, after the model (e.g. Studio's superadmin Debug switch). */
  leftExtra?: ReactNode
  memoryScope: MemoryScope
  onMemoryScopeChange: (scope: MemoryScope) => void
  /** Right side, before Usage (Todo, Files, Apps buttons). */
  rightExtra?: ReactNode
  usage: TokenUsage
  isStreaming: boolean
  sessionStartTime: number | null
  /** Rendered under the bar (e.g. the model credential banner). */
  below?: ReactNode
}

/**
 * The bar above a chat (Studio chat and the desktop app's platform chats):
 * the model, the per-session memory scope (team / personal) and token usage.
 */
export default function ChatToolbar({
  model, leftExtra, memoryScope, onMemoryScopeChange, rightExtra, usage, isStreaming, sessionStartTime, below,
}: ChatToolbarProps) {
  return (
    <>
      <div className="flex shrink-0 items-center justify-between border-b border-border bg-transparent px-3 py-1.5">
        <div className="flex items-center gap-1.5">
          {model}
          {leftExtra}
          {/* Per-session memory scope toggle — defaults to team */}
          <button
            type="button"
            onClick={() => onMemoryScopeChange(memoryScope === 'team' ? 'personal' : 'team')}
            className={`flex items-center gap-1.5 rounded-full px-2.5 py-1 text-[11px] font-medium transition-colors ${
              memoryScope === 'team'
                ? 'border border-primary/30 bg-primary/10 text-primary hover:bg-primary/15'
                : 'border border-blue-500/30 bg-blue-500/10 text-blue-500 hover:bg-blue-500/15'
            }`}
            title={memoryScope === 'team'
              ? 'Team mode: memories are shared with the team. Click to switch to personal for this session.'
              : 'Personal mode: memories are private to you for this session. Click to switch back to team.'}
          >
            {memoryScope === 'team' ? <Users size={11} /> : <User size={11} />}
            <span>{memoryScope === 'team' ? 'Team' : 'Personal'}</span>
          </button>
        </div>
        <div className="flex items-center gap-1.5">
          {rightExtra}
          <UsagePopover usage={usage} isStreaming={isStreaming} sessionStartTime={sessionStartTime} />
        </div>
      </div>
      {below}
    </>
  )
}
