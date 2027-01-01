import { CODE_CLOUD_APP } from '@/api/code'
import CodeCloudMain from './CodeCloudMain'
import CodeSidebar from './CodeSidebar'
import useCodeCloud from './useCodeCloud'

export { CodeSessionPlaceholder } from './CodeCloudMain'

export interface CodeAppProps {
  theme: 'dark' | 'light'
  sessionId: string
  /** Project page route (#/code/p/:projectId); empty when not on a project. */
  projectId?: string
  /** Code sub-page ('import' for #/code/import, 'processes' for Process Studio); empty otherwise. */
  subView?: string
  /** Process Studio: the selected process id (#/code/processes/:id). */
  subKey?: string
  onNavigate: (path: string) => void
}

export default function CodeApp({ theme, sessionId, projectId = '', subView = '', subKey = '', onNavigate }: CodeAppProps) {
  const data = useCodeCloud({ sessionId, projectId, onNavigate })

  return (
    <div className="flex h-full min-h-0 flex-1 bg-background" data-app={CODE_CLOUD_APP} data-mode={theme}>
      <CodeSidebar
        sessions={data.sessions}
        loading={data.loading}
        error={data.listError}
        activeId={sessionId}
        onNavigate={onNavigate}
        onRetry={data.retryList}
        projects={data.projects}
        projectsLoading={data.projectsLoading}
        activeProjectId={projectId}
        activeView={!sessionId && !projectId && subView === 'processes' ? 'processes' : undefined}
        onNewProjectSession={id => { void data.newProjectSession(id) }}
      />
      <main className="flex min-w-0 flex-1 flex-col min-h-0">
        <CodeCloudMain
          data={data}
          theme={theme}
          sessionId={sessionId}
          projectId={projectId}
          subView={subView}
          subKey={subKey}
          onNavigate={onNavigate}
        />
      </main>
    </div>
  )
}
