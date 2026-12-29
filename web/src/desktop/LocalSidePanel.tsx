import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { Activity, FolderTree, GitBranch, Globe, ListChecks, Loader2, Server, SquareTerminal, type LucideIcon } from 'lucide-react'

import type { PlanMessage } from '@/components/chat/chatTypes'
import CodePlanPane from '@/code/CodePlanPane'
import FilesPane from '@/code/FilesPane'
import GitPane from '@/code/GitPane'
import PreviewPane from '@/code/PreviewPane'
import ServicesPane from '@/code/ServicesPane'
import { planProgress } from '@/code/planProgress'
import SandboxTerminal from '@/components/SandboxTerminal'
import { cn } from '@/lib/utils'
import { localFiles, localGitSource, localPorts, localServices, openInEngine, OpenTarget, revealLabel, terminalWsUrl } from './localWorkbench'

/** Tabs of the local session side panel. */
export const LocalPanelTab = { Plan: 'plan', Files: 'files', Git: 'git', Terminal: 'terminal', Preview: 'preview', Services: 'services' } as const
export type LocalPanelTabId = typeof LocalPanelTab[keyof typeof LocalPanelTab]

const TABS: { id: LocalPanelTabId; label: string; Icon: LucideIcon }[] = [
  { id: LocalPanelTab.Plan, label: 'Plan', Icon: ListChecks },
  { id: LocalPanelTab.Files, label: 'Files', Icon: FolderTree },
  { id: LocalPanelTab.Git, label: 'Git', Icon: GitBranch },
  { id: LocalPanelTab.Terminal, label: 'Terminal', Icon: SquareTerminal },
  { id: LocalPanelTab.Preview, label: 'Preview', Icon: Globe },
  { id: LocalPanelTab.Services, label: 'Services', Icon: Activity },
]

export const LOCAL_PREVIEW_EMPTY = 'When you or the agent start a server in this folder, it appears here.'
export const LOCAL_NO_MAKEFILE = 'Add a Makefile to this folder, or ask the agent to create one. Its targets show here and run on this Mac.'
export const LOCAL_NO_MAKE = 'make is not installed on this Mac (run xcode-select --install); targets cannot be run.'
export const LOCAL_PREVIEW_ERROR = 'Could not scan for running apps (lsof is required).'

function currentTheme(): 'dark' | 'light' {
  return typeof document !== 'undefined' && document.documentElement.classList.contains('dark') ? 'dark' : 'light'
}

/** The user's login shell in the session folder; it lives while mounted. */
function LocalTerminal({ repoId, sessionId, root }: { repoId: string; sessionId: string; root: string }) {
  const [url, setUrl] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [theme, setTheme] = useState(currentTheme)
  useEffect(() => {
    if (typeof MutationObserver === 'undefined') return
    const obs = new MutationObserver(() => setTheme(currentTheme()))
    obs.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
    return () => obs.disconnect()
  }, [])
  useEffect(() => {
    let cancelled = false
    terminalWsUrl(repoId, sessionId)
      .then(u => { if (!cancelled) setUrl(u) })
      .catch(err => { if (!cancelled) setError(err instanceof Error ? err.message : String(err)) })
    return () => { cancelled = true }
  }, [repoId, sessionId])
  if (error) return <p role="alert" className="p-4 text-xs text-destructive">{error}</p>
  if (!url) return <div className="flex justify-center py-10"><Loader2 className="size-4 animate-spin text-primary" aria-label="Starting terminal" /></div>
  return (
    <div className="h-full p-2">
      <SandboxTerminal wsUrl={url} theme={theme} banner={root} reconnectable />
    </div>
  )
}

/** A request to show a tab (and, for Files, a file); `seq` changes per request. */
export interface LocalPanelFocus {
  tab: LocalPanelTabId
  seq: number
  path?: string
}

export interface LocalSidePanelProps {
  repoId: string
  sessionId: string
  /** Folder the session works in (shown in the panel header). */
  root: string
  branch: string
  plan: PlanMessage | null
  onApprovePlan?: () => void
  /** The agent is working (plan approval would race it). */
  streaming?: boolean
  /** Bumped after every turn: Files and Git reload. */
  refreshSignal?: number
  focus?: LocalPanelFocus
  /** Called after the Git tab changed the repository. */
  onGitChanged?: () => void
}

/**
 * Right-hand panel of a local session, laid out like Code Cloud's sandbox
 * panel. Panes mount the first time their tab opens and stay mounted, so a
 * pane keeps its state (open file, diff, scroll) while switching tabs.
 */
export default function LocalSidePanel({
  repoId, sessionId, root, branch, plan, onApprovePlan, streaming, refreshSignal = 0, focus, onGitChanged,
}: LocalSidePanelProps) {
  const initial = focus?.tab ?? LocalPanelTab.Plan
  const [tab, setTab] = useState<LocalPanelTabId>(initial)
  const [mounted, setMounted] = useState<Set<LocalPanelTabId>>(() => new Set([initial]))
  const [filesOpen, setFilesOpen] = useState<{ path: string; seq: number } | undefined>()

  const select = (id: LocalPanelTabId) => {
    setTab(id)
    setMounted(prev => (prev.has(id) ? prev : new Set(prev).add(id)))
  }
  useEffect(() => {
    if (!focus) return
    if (focus.tab === LocalPanelTab.Files && focus.path) {
      setFilesOpen(f => ({ path: focus.path!, seq: (f?.seq ?? 0) + 1 }))
    }
    select(focus.tab)
  }, [focus?.seq]) // eslint-disable-line react-hooks/exhaustive-deps

  const files = useMemo(() => localFiles(repoId), [repoId])
  const git = useMemo(() => localGitSource(repoId), [repoId])
  const ports = useMemo(() => localPorts(repoId), [repoId])
  const services = useMemo(() => localServices(repoId), [repoId])
  const progress = plan ? planProgress(plan) : null
  const [previewError, setPreviewError] = useState<string | null>(null)

  const pane = (id: LocalPanelTabId): ReactNode => {
    const visible = tab === id
    switch (id) {
      case LocalPanelTab.Plan:
        return <CodePlanPane plan={plan} visible={visible} disabled={streaming} onApprove={onApprovePlan} />
      case LocalPanelTab.Files:
        return (
          <FilesPane sessionId={sessionId} visible={visible} refreshSignal={refreshSignal}
            list={files.list} read={files.read} download={files.download} downloadLabel={revealLabel()} openPath={filesOpen} />
        )
      case LocalPanelTab.Git:
        return <GitPane sessionId={sessionId} visible={visible} refreshSignal={refreshSignal} source={git} onChanged={onGitChanged} />
      case LocalPanelTab.Terminal:
        return <LocalTerminal repoId={repoId} sessionId={sessionId} root={root} />
      case LocalPanelTab.Services:
        return <ServicesPane sessionId={sessionId} visible={visible} source={services} noMakefileHint={LOCAL_NO_MAKEFILE} noMakeText={LOCAL_NO_MAKE} />
      case LocalPanelTab.Preview:
        return (
          <div className="flex h-full min-h-0 flex-col">
            {previewError && <p role="alert" className="border-b border-border px-3 py-1.5 text-xs text-destructive">{previewError}</p>}
            <div className="min-h-0 flex-1">
              <PreviewPane sessionId={sessionId} visible={visible} refreshSignal={refreshSignal} scan={ports}
                openExternal={p => {
                  setPreviewError(null)
                  openInEngine(repoId, sessionId, { url: p.url, target: OpenTarget.Browser })
                    .catch(err => setPreviewError(`Could not open the browser: ${err instanceof Error ? err.message : String(err)}`))
                }}
                emptyText={LOCAL_PREVIEW_EMPTY} scanErrorText={LOCAL_PREVIEW_ERROR} />
            </div>
          </div>
        )
    }
  }

  return (
    <aside className="flex h-full min-h-0 flex-col border-l border-border bg-[color:var(--header-background)]" aria-label="Session panel">
      <div className="flex items-center gap-2 px-3 pt-3 pb-2">
        <span className="flex size-6 items-center justify-center rounded-md bg-muted text-muted-foreground"><Server className="size-3.5" aria-hidden /></span>
        <div className="min-w-0">
          <p className="truncate font-mono text-[11px] text-foreground" title={root}>{root}</p>
          <p className="text-[10px] text-muted-foreground">This Mac · {branch || 'no branch'}</p>
        </div>
      </div>
      <div role="tablist" aria-label="Session views" className="flex gap-1 overflow-x-auto border-b border-border px-2">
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
            {id === LocalPanelTab.Plan && progress && progress.total > 0 && (
              <span className={cn('rounded-full px-1.5 text-[10px] tabular-nums', progress.running ? 'bg-primary/15 text-primary' : 'bg-muted text-muted-foreground')} data-testid="plan-tab-count">
                {progress.done}/{progress.total}
              </span>
            )}
          </button>
        ))}
      </div>
      <div className="relative min-h-0 flex-1">
        {TABS.map(({ id, label }) => mounted.has(id) && (
          <div key={id} role="tabpanel" aria-label={label} className={cn('absolute inset-0', tab === id ? 'block' : 'hidden')}>
            {pane(id)}
          </div>
        ))}
      </div>
    </aside>
  )
}
