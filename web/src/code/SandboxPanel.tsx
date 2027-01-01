import { useEffect, useState, type ReactNode } from 'react'
import { Activity, Cpu, FolderTree, Loader2, GitBranch, Globe, ListChecks, Play, Server, SquareTerminal, Workflow, type LucideIcon } from 'lucide-react'

import { codeTerminalWsUrl, hasCodeTerminalResolver, resolveCodeTerminalWsUrl, type CodeProcessView } from '@/api/code'
import SandboxTerminal from '@/components/SandboxTerminal'
import { Button } from '@/components/ui/button'
import type { PlanMessage } from '@/components/chat/chatTypes'
import { buildPath } from '@/hooks/useHashRouter'
import { cn } from '@/lib/utils'
import BrowserOnlyNotice from './BrowserOnlyNotice'
import CodePlanPane from './CodePlanPane'
import { planProgress } from './planProgress'
import BrowserPane from './BrowserPane'
import { BrowserViewerKind } from './browserView'
import { processBadge } from './processBadge'
import FilesPane from './FilesPane'
import GitPane from './GitPane'
import PreviewPane from './PreviewPane'
import ProcessPane from './ProcessPane'
import ServicesPane from './ServicesPane'
import { useCodeHost } from './codeHost'

import { SandboxTab, type SandboxTabId } from './sandboxTabs'

const TABS: { id: SandboxTabId; label: string; Icon: LucideIcon }[] = [
  { id: SandboxTab.Plan, label: 'Plan', Icon: ListChecks },
  { id: SandboxTab.Process, label: 'Process', Icon: Workflow },
  { id: SandboxTab.Preview, label: 'Preview', Icon: Globe },
  { id: SandboxTab.Services, label: 'Services', Icon: Activity },
  { id: SandboxTab.Terminal, label: 'Terminal', Icon: SquareTerminal },
  { id: SandboxTab.Files, label: 'Files', Icon: FolderTree },
  { id: SandboxTab.Git, label: 'Git', Icon: GitBranch },
  { id: SandboxTab.Compute, label: 'Computer', Icon: Cpu },
]

export interface SandboxPanelProps {
  sessionId: string
  container?: string
  /** What the container was built from, e.g. "Env v1" or "@base". */
  source?: string
  theme: 'dark' | 'light'
  running: boolean
  refreshSignal: number
  onResume: () => void
  resuming?: boolean
  /** Bumped when git state changes elsewhere (header push/pull). */
  gitSignal?: number
  /** Called after the Git tab changes the repository. */
  onGitChanged?: () => void
  /** The session's latest plan or setup checklist (Plan tab). */
  plan?: PlanMessage | null
  onApprovePlan?: () => void
  /** The agent is working (disables plan approval). */
  streaming?: boolean
  /** Selects a tab from outside; `seq` changes on every request. `path`
   *  (Files tab) opens that workspace file directly. */
  focus?: { tab: SandboxTabId; seq: number; path?: string }
  /** Bumped when the agent uses a browser tool (Computer tab shows the browser). */
  browserSignal?: number
  /** The container is still starting (tabs wait for it). */
  starting?: boolean
  /** Bound project (Services tab pin toggles). */
  projectId?: string
  /** Called after the Services tab changed the pinned targets. */
  onPinsChanged?: (pinned: string[]) => void
  /** The session's process run (Process tab badge). */
  process?: CodeProcessView | null
  /** Bumped when the session view changed the process run. */
  processSignal?: number
  /** Called with every view the Process tab loads. */
  onProcessView?: (view: CodeProcessView) => void
  /** Bumped to scroll the Process tab to the Delivery Dossier. */
  dossierSignal?: number
  /** Opens a role's session in the transcript (Process tab). */
  onOpenRole?: (roleId: string) => void
}

/** Tabs that render while the container is stopped (they read stored state). */
const STOPPED_TABS: readonly SandboxTabId[] = [SandboxTab.Plan, SandboxTab.Process]

export default function SandboxPanel({ sessionId, container, source = '@base', theme, running, refreshSignal, onResume, resuming, gitSignal = 0, onGitChanged, plan = null, onApprovePlan, streaming, focus, browserSignal = 0, starting = false, projectId, onPinsChanged, process = null, processSignal = 0, onProcessView, onOpenRole, dossierSignal = 0 }: SandboxPanelProps) {
  const initial = focus?.tab ?? SandboxTab.Preview
  const [tab, setTab] = useState<SandboxTabId>(initial)
  // Panes mount on first open and stay mounted (terminal keeps its shell).
  const [mounted, setMounted] = useState<Set<SandboxTabId>>(() => new Set([initial]))

  // The file the Files tab opens next (links from chat, cards and the board).
  // Only the focus effect below sets it, also for the focus the panel opens
  // with, so a link into a closed panel reads the file once.
  const [filesOpen, setFilesOpen] = useState<{ path: string; seq: number } | undefined>()

  const select = (id: SandboxTabId) => {
    setTab(id)
    setMounted(prev => (prev.has(id) ? prev : new Set(prev).add(id)))
  }
  const openFile = (path: string) => {
    setFilesOpen(f => ({ path, seq: (f?.seq ?? 0) + 1 }))
    select(SandboxTab.Files)
  }
  useEffect(() => {
    if (!focus) return
    if (focus.tab === SandboxTab.Files && focus.path) openFile(focus.path)
    else select(focus.tab)
  }, [focus?.seq]) // eslint-disable-line react-hooks/exhaustive-deps

  const host = useCodeHost()
  const route = buildPath('code', { sessionId })
  const progress = plan ? planProgress(plan) : null
  const badge = processBadge(process)

  const pane = (id: SandboxTabId): ReactNode => {
    const visible = tab === id
    switch (id) {
      case SandboxTab.Plan:
        return <CodePlanPane plan={plan} visible={visible} disabled={streaming} onApprove={onApprovePlan} />
      case SandboxTab.Process:
        return <ProcessPane sessionId={sessionId} visible={visible} running={running} streaming={streaming} refreshSignal={processSignal} onView={onProcessView} onOpenRole={onOpenRole} onOpenFile={openFile} dossierSignal={dossierSignal} />
      case SandboxTab.Preview:
        if (!host.preview) return <BrowserOnlyNotice what="the preview" route={route} />
        return <PreviewPane sessionId={sessionId} visible={visible} refreshSignal={refreshSignal} />
      case SandboxTab.Services:
        return <ServicesPane sessionId={sessionId} visible={visible} projectId={projectId} onPinsChanged={onPinsChanged} />
      case SandboxTab.Terminal:
        if (!host.terminal) return <BrowserOnlyNotice what="the terminal" route={route} />
        // The web has no resolver: the terminal connects synchronously to the
        // same host, exactly as before. The desktop resolves a fresh engine
        // ticket on every connect.
        return (
          <div className="h-full p-2">
            <SandboxTerminal wsUrl={codeTerminalWsUrl(sessionId)} resolveUrl={hasCodeTerminalResolver() ? () => resolveCodeTerminalWsUrl(sessionId) : undefined} theme={theme} banner={`Connected to ${container || 'session container'}`} reconnectable />
          </div>
        )
      case SandboxTab.Files:
        return <FilesPane sessionId={sessionId} visible={visible} refreshSignal={refreshSignal} openPath={filesOpen} />
      case SandboxTab.Git:
        return <GitPane sessionId={sessionId} visible={visible} refreshSignal={refreshSignal + gitSignal} onChanged={onGitChanged} />
      case SandboxTab.Compute:
        if (!host.computer) return <BrowserOnlyNotice what="the computer view" route={route} />
        return <BrowserPane sessionId={sessionId} visible={visible} running={running} activitySignal={browserSignal} viewerKind={BrowserViewerKind.Code} />
    }
  }

  return (
    <aside className="flex h-full min-h-0 flex-col border-l border-border bg-[color:var(--header-background)]" aria-label="Sandbox">
      <div className="flex items-center gap-2 px-3 pt-3 pb-2">
        <span className="flex size-6 items-center justify-center rounded-md bg-muted text-muted-foreground"><Server className="size-3.5" aria-hidden /></span>
        <div className="min-w-0">
          <p className="truncate font-mono text-[11px] text-foreground" title={container}>{container || 'session container'}</p>
          <p className="text-[10px] text-muted-foreground">from {source} · isolated</p>
        </div>
      </div>
      <div role="tablist" aria-label="Sandbox views" className="flex gap-1 overflow-x-auto border-b border-border px-2">
        {TABS.map(({ id, label, Icon }) => (
          <button
            key={id}
            type="button"
            role="tab"
            aria-selected={tab === id}
            onClick={() => select(id)}
            className={cn(
              '-mb-px inline-flex items-center gap-1.5 border-b-2 px-2.5 py-2 text-xs font-medium transition',
              tab === id ? 'border-primary text-foreground' : 'border-transparent text-muted-foreground hover:text-foreground',
            )}
          >
            <Icon className="size-3.5" aria-hidden />
            {label}
            {id === SandboxTab.Plan && progress && progress.total > 0 && (
              <span className={cn('rounded-full px-1.5 text-[10px] tabular-nums', progress.running ? 'bg-primary/15 text-primary' : 'bg-muted text-muted-foreground')} data-testid="plan-tab-count">
                {progress.done}/{progress.total}
              </span>
            )}
            {id === SandboxTab.Process && badge && (
              <span
                className={cn('rounded-full px-1.5 text-[10px] tabular-nums',
                  badge.tone === 'active' ? 'bg-primary/15 text-primary' : badge.tone === 'done' ? 'text-[color:var(--success)]' : badge.tone === 'failed' ? 'bg-destructive/15 text-destructive' : 'bg-muted text-muted-foreground')}
                data-testid="process-tab-badge"
              >
                {badge.text}
              </span>
            )}
          </button>
        ))}
      </div>
      <div className="relative min-h-0 flex-1">
        {STOPPED_TABS.includes(tab) || running ? (
          TABS.filter(({ id }) => running || STOPPED_TABS.includes(id)).map(({ id }) => mounted.has(id) && (
            <div key={id} role="tabpanel" className={cn('absolute inset-0', tab === id ? 'block' : 'hidden')}>
              {pane(id)}
            </div>
          ))
        ) : starting ? (
          <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center" data-testid="sandbox-starting">
            <span className="flex size-12 items-center justify-center rounded-2xl bg-muted text-muted-foreground"><Loader2 className="size-5 animate-spin" aria-hidden /></span>
            <p className="text-sm font-medium text-foreground">Container starting</p>
            <p className="max-w-xs text-xs text-muted-foreground">The tabs open once the session is ready.</p>
          </div>
        ) : (
          <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center">
            <span className="flex size-12 items-center justify-center rounded-2xl bg-muted text-muted-foreground"><Server className="size-5" aria-hidden /></span>
            <p className="text-sm font-medium text-foreground">Container stopped</p>
            <p className="max-w-xs text-xs text-muted-foreground">Files and history are kept. Resume to restart the container and its services.</p>
            <Button size="sm" onClick={onResume} disabled={resuming}><Play className="size-3.5" aria-hidden /> Resume</Button>
          </div>
        )}
      </div>
    </aside>
  )
}
