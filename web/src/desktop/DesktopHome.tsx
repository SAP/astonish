import { FolderPlus } from 'lucide-react'

import type { CodeProject } from '@/api/code'
import { Button } from '@/components/ui/button'
import LocalHome, { type LocalStartRequest } from './LocalHome'
import LocalSessionView from './LocalSessionView'
import type { LocalSession, Repository } from './localEngine'

export const DesktopView = {
  Repository: 'repository',
  Session: 'session',
} as const
export type DesktopViewId = typeof DesktopView[keyof typeof DesktopView]

export interface DesktopSelection {
  repoId: string
  sessionId: string | null
}

export function viewOf(selection: DesktopSelection | null): DesktopViewId {
  return selection?.sessionId ? DesktopView.Session : DesktopView.Repository
}

export interface DesktopHomeProps {
  repositories: Repository[]
  loading: boolean
  selected: Repository | null
  sessionId: string | null
  /** Sessions of the selected repository (title, read-only). */
  sessions: LocalSession[]
  onAdd: () => void
  onStart: (request: LocalStartRequest) => void
  starting?: boolean
  startError?: string | null
  /** Bumped by the sidebar +: focus the start page composer. */
  composeSignal?: number
  /** Called after each turn ends (the sessions list refreshes). */
  onChanged?: () => void
  onStreamingChange?: (streaming: boolean) => void
  /** Opens Settings at Models & providers (from the model chip). */
  onManageProviders?: () => void
  /** The default or session model changed. */
  onModelChanged?: () => void
  /** The Code Cloud project matching the selected repository's origin; null hides the Cloud buttons. */
  cloudProject?: CodeProject | null
  /** Open in Cloud on the repository page. */
  onOpenInCloud?: (project: CodeProject) => Promise<void>
  /** Continue in Cloud started this Cloud session. */
  onContinueInCloud?: (sessionId: string) => void
}

function placeholder(id: string): LocalSession {
  return { id, title: '', updatedAt: '', messageCount: 0, working: false, readOnly: false }
}

/** Main area: the repository start page or an open session (sessions are listed in the sidebar). */
export default function DesktopHome({
  repositories, loading, selected, sessionId, sessions, onAdd, onStart, starting, startError, onChanged, onStreamingChange, composeSignal = 0,
  onManageProviders, onModelChanged, cloudProject = null, onOpenInCloud, onContinueInCloud,
}: DesktopHomeProps) {
  if (loading && repositories.length === 0) {
    return (
      <div className="flex h-full items-center justify-center" aria-label="Loading">
        <div className="w-80 space-y-3">
          <div className="h-6 animate-pulse rounded bg-muted" />
          <div className="h-4 animate-pulse rounded bg-muted" />
        </div>
      </div>
    )
  }

  if (repositories.length === 0) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-4 px-8 text-center">
        <h1 className="text-xl font-semibold text-foreground">Add a folder to start</h1>
        <p className="max-w-md text-sm text-muted-foreground">
          Astonish works on folders on this computer using the same configuration as <code>astonish code</code>.
        </p>
        <Button onClick={onAdd}><FolderPlus /> Add folder</Button>
      </div>
    )
  }

  if (!selected) {
    return (
      <div className="flex h-full items-center justify-center text-sm text-muted-foreground">
        Select a repository
      </div>
    )
  }

  if (sessionId) {
    const session = sessions.find(s => s.id === sessionId) ?? placeholder(sessionId)
    return (
      <LocalSessionView
        key={session.id}
        repository={selected}
        session={session}
        onChanged={onChanged}
        onStreamingChange={onStreamingChange}
        onManageProviders={onManageProviders}
        onModelChanged={onModelChanged}
        cloudProject={cloudProject}
        onContinueInCloud={onContinueInCloud}
      />
    )
  }

  return <LocalHome key={selected.id} repository={selected} onStart={onStart} starting={starting} error={startError} focusSignal={composeSignal}
    onManageProviders={onManageProviders} onModelChanged={onModelChanged} cloudProject={cloudProject} onOpenInCloud={onOpenInCloud} />
}
