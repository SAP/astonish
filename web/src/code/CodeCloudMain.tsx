import { Loader2 } from 'lucide-react'

import type { CodeSession } from '@/api/code'
import { buildPath } from '@/hooks/useHashRouter'
import CodeHome from './CodeHome'
import CodeSessionView from './CodeSessionView'
import ImportProjectView from './ImportProjectView'
import ProjectView from './ProjectView'
import ProcessStudio from './ProcessStudio'
import type { CodeCloudData } from './useCodeCloud'

export interface CodeCloudMainProps {
  data: CodeCloudData
  theme: 'dark' | 'light'
  sessionId: string
  projectId?: string
  /** 'import' or 'processes'; empty otherwise. */
  subView?: string
  /** Process Studio: the selected process id. */
  subKey?: string
  onNavigate: (path: string) => void
}

/** Shown while a deep-linked session loads, when it no longer exists, or
 * when its lookup failed (with a Retry button). */
export function CodeSessionPlaceholder({ session, missing, error, onRetry }: { session?: CodeSession; missing?: boolean; error?: string | null; onRetry?: () => void }) {
  if (error) {
    return (
      <div className="flex h-full min-h-0 flex-col items-center justify-center gap-2 px-6 text-center">
        <p className="text-sm font-medium text-foreground">Couldn't load the session: {error}</p>
        {onRetry && (
          <button type="button" onClick={onRetry} className="mt-1 rounded-md border border-border px-3 py-1 text-xs text-foreground hover:bg-muted">
            Retry
          </button>
        )}
      </div>
    )
  }
  if (missing) {
    return (
      <div className="flex h-full min-h-0 flex-col items-center justify-center gap-2 px-6 text-center">
        <p className="text-sm font-medium text-foreground">Session not found</p>
        <p className="text-xs text-muted-foreground">It may have been deleted. Start a new one from the sidebar.</p>
      </div>
    )
  }
  return (
    <div className="flex h-full min-h-0 flex-col items-center justify-center gap-3 px-6 text-center">
      <Loader2 className="size-5 animate-spin text-primary" aria-hidden />
      <div>
        <p className="text-sm font-medium text-foreground">{session?.title || 'Code session'}</p>
        <p className="mt-1 text-xs text-muted-foreground">Loading session…</p>
      </div>
    </div>
  )
}

/** The Code Cloud main area: session, project, import, Process Studio or the new-session home. */
export default function CodeCloudMain({ data, theme, sessionId, projectId = '', subView = '', subKey = '', onNavigate }: CodeCloudMainProps) {
  if (sessionId) {
    return data.activeSession ? (
      <CodeSessionView
        key={sessionId}
        session={data.activeSession}
        theme={theme}
        onChanged={data.refreshAll}
        onNavigate={onNavigate}
      />
    ) : (
      <CodeSessionPlaceholder key={sessionId} missing={data.missing} error={data.lookupError} onRetry={data.retryLookup} />
    )
  }
  if (projectId) {
    return (
      <ProjectView
        key={projectId}
        projectId={projectId}
        sessions={data.sessions}
        onNavigate={onNavigate}
        onChanged={data.refreshAll}
      />
    )
  }
  if (subView === 'import') {
    return <ImportProjectView onNavigate={onNavigate} onChanged={() => { void data.refreshProjects() }} />
  }
  if (subView === 'processes') {
    return <ProcessStudio packId={subKey} onNavigate={onNavigate} />
  }
  return (
    <CodeHome
      onStart={req => { void data.start(req) }}
      starting={data.starting}
      error={data.startError}
      onRetry={data.retryStart}
      onDismissError={data.dismissStartError}
      projects={data.projects}
      onImport={() => onNavigate(buildPath('code', { subView: 'import' }))}
    />
  )
}
