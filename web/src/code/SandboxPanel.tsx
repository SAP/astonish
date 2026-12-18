import { useState, type ReactNode } from 'react'
import { Activity, FolderTree, GitBranch, Globe, Monitor, Play, Server, SquareTerminal, type LucideIcon } from 'lucide-react'

import { codeTerminalWsUrl } from '@/api/code'
import SandboxTerminal from '@/components/SandboxTerminal'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import BrowserPane from './BrowserPane'
import FilesPane from './FilesPane'
import GitPane from './GitPane'
import PreviewPane from './PreviewPane'
import ServicesPane from './ServicesPane'

const SandboxTab = { Preview: 'preview', Services: 'services', Terminal: 'terminal', Files: 'files', Git: 'git', Browser: 'browser' } as const
type SandboxTabId = typeof SandboxTab[keyof typeof SandboxTab]

const TABS: { id: SandboxTabId; label: string; Icon: LucideIcon }[] = [
  { id: SandboxTab.Preview, label: 'Preview', Icon: Globe },
  { id: SandboxTab.Services, label: 'Services', Icon: Activity },
  { id: SandboxTab.Terminal, label: 'Terminal', Icon: SquareTerminal },
  { id: SandboxTab.Files, label: 'Files', Icon: FolderTree },
  { id: SandboxTab.Git, label: 'Git', Icon: GitBranch },
  { id: SandboxTab.Browser, label: 'Browser', Icon: Monitor },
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
}

export default function SandboxPanel({ sessionId, container, source = '@base', theme, running, refreshSignal, onResume, resuming, gitSignal = 0, onGitChanged }: SandboxPanelProps) {
  const [tab, setTab] = useState<SandboxTabId>(SandboxTab.Preview)
  // Panes mount on first open and stay mounted (terminal keeps its shell).
  const [mounted, setMounted] = useState<Set<SandboxTabId>>(() => new Set([SandboxTab.Preview]))

  const select = (id: SandboxTabId) => {
    setTab(id)
    setMounted(prev => (prev.has(id) ? prev : new Set(prev).add(id)))
  }

  const pane = (id: SandboxTabId): ReactNode => {
    const visible = tab === id
    switch (id) {
      case SandboxTab.Preview:
        return <PreviewPane sessionId={sessionId} visible={visible} refreshSignal={refreshSignal} />
      case SandboxTab.Services:
        return <ServicesPane sessionId={sessionId} visible={visible} />
      case SandboxTab.Terminal:
        return (
          <div className="h-full p-2">
            <SandboxTerminal wsUrl={codeTerminalWsUrl(sessionId)} theme={theme} banner={`Connected to ${container || 'session container'}`} reconnectable />
          </div>
        )
      case SandboxTab.Files:
        return <FilesPane sessionId={sessionId} visible={visible} refreshSignal={refreshSignal} />
      case SandboxTab.Git:
        return <GitPane sessionId={sessionId} visible={visible} refreshSignal={refreshSignal + gitSignal} onChanged={onGitChanged} />
      case SandboxTab.Browser:
        return <BrowserPane sessionId={sessionId} visible={visible} />
    }
  }

  return (
    <aside className="flex h-full min-h-0 flex-col border-l border-border bg-[color:var(--panel-bg,var(--card))]" aria-label="Sandbox">
      <div className="flex items-center gap-2 px-3 pt-3 pb-2">
        <span className="flex size-6 items-center justify-center rounded-md bg-muted text-muted-foreground"><Server className="size-3.5" aria-hidden /></span>
        <div className="min-w-0">
          <p className="truncate font-mono text-[11px] text-foreground" title={container}>{container || 'session container'}</p>
          <p className="text-[10px] text-muted-foreground">from {source} · isolated</p>
        </div>
      </div>
      <div role="tablist" aria-label="Sandbox views" className="flex gap-1 border-b border-border px-2">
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
          </button>
        ))}
      </div>
      <div className="relative min-h-0 flex-1">
        {running ? (
          TABS.map(({ id }) => mounted.has(id) && (
            <div key={id} role="tabpanel" className={cn('absolute inset-0', tab === id ? 'block' : 'hidden')}>
              {pane(id)}
            </div>
          ))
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
