import { Component, type ReactNode } from 'react'
import { ArrowLeft, RotateCcw } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import type { ConfigSummary, Repository } from '../localEngine'
import AboutPane from './AboutPane'
import AppearancePane from './AppearancePane'
import CodeIntelPane from './CodeIntelPane'
import McpServersPane from './McpServersPane'
import PermissionsPane from './PermissionsPane'
import SkillsPane from './SkillsPane'
import TerminalThemeSetting from './TerminalThemeSetting'
import WebSearchPane from './WebSearchPane'
import ProvidersPane from './ProvidersPane'
import { SETTINGS_SECTIONS, SettingsSection, type SettingsSectionId } from './settingsSections'

export interface SettingsViewProps {
  section: SettingsSectionId
  onSectionChange: (section: SettingsSectionId) => void
  onBack: () => void
  /** Called after any settings write (refreshes the config summary). */
  onConfigChanged: () => void
  config: ConfigSummary | null
  repositories: Repository[]
  engineVersion: string
}

interface BoundaryState { error: Error | null }

/** Keeps a failing pane from taking the whole view down. */
class PaneBoundary extends Component<{ children: ReactNode; resetKey: string }, BoundaryState> {
  state: BoundaryState = { error: null }
  static getDerivedStateFromError(error: Error): BoundaryState { return { error } }
  componentDidUpdate(prev: { resetKey: string }) {
    if (prev.resetKey !== this.props.resetKey && this.state.error) this.setState({ error: null })
  }
  render() {
    if (this.state.error) {
      return (
        <div role="alert" className="space-y-2 rounded-xl border border-destructive/30 bg-destructive/10 p-4 text-sm text-destructive">
          <p>This section failed to load: {this.state.error.message}</p>
          <Button size="sm" variant="outline" onClick={() => this.setState({ error: null })}><RotateCcw className="size-3.5" aria-hidden /> Retry</Button>
        </div>
      )
    }
    return this.props.children
  }
}

export type PaneRenderer = (props: SettingsViewProps) => ReactNode

/** Extra panes added by later sections (keyed by section id). */
export const EXTRA_PANES: Partial<Record<SettingsSectionId, PaneRenderer>> = {}

const PANES: Partial<Record<SettingsSectionId, PaneRenderer>> = {
  [SettingsSection.Models]: p => <ProvidersPane config={p.config} onConfigChanged={p.onConfigChanged} />,
  [SettingsSection.WebSearch]: p => <WebSearchPane onConfigChanged={p.onConfigChanged} />,
  [SettingsSection.Mcp]: p => <McpServersPane onConfigChanged={p.onConfigChanged} />,
  [SettingsSection.Skills]: p => <SkillsPane onConfigChanged={p.onConfigChanged} />,
  [SettingsSection.CodeIntel]: p => <CodeIntelPane repositories={p.repositories} onConfigChanged={p.onConfigChanged} />,
  [SettingsSection.Permissions]: () => <PermissionsPane />,
  [SettingsSection.Appearance]: () => <AppearancePane><TerminalThemeSetting /></AppearancePane>,
  [SettingsSection.About]: p => <AboutPane version={p.engineVersion} configDir={p.config?.configDir ?? ''} />,
}

/** The Settings screen: section nav on the left, the pane on the right. */
export default function SettingsView(props: SettingsViewProps) {
  const { section, onSectionChange, onBack } = props
  const render = EXTRA_PANES[section] ?? PANES[section]
  return (
    <div className="flex h-full min-h-0 flex-col">
      <header className="flex h-12 shrink-0 items-center gap-2 border-b border-border px-4">
        <Button size="sm" variant="ghost" aria-label="Back" onClick={onBack}><ArrowLeft className="size-4" aria-hidden /></Button>
        <h1 className="text-sm font-semibold text-foreground">Settings</h1>
      </header>
      <div className="flex min-h-0 flex-1">
        <nav aria-label="Settings sections" className="w-56 shrink-0 space-y-0.5 border-r border-border p-2">
          {SETTINGS_SECTIONS.map(s => {
            const Icon = s.icon
            return (
              <button key={s.id} type="button" aria-current={s.id === section ? 'page' : undefined} onClick={() => onSectionChange(s.id)}
                className={cn('flex w-full items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-sm transition',
                  s.id === section ? 'bg-[color:var(--item-active)] text-foreground' : 'text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground')}>
                <Icon className="size-4" aria-hidden /> {s.label}
              </button>
            )
          })}
        </nav>
        <main className="min-w-0 flex-1 overflow-y-auto">
          <div className="mx-auto max-w-3xl p-6">
            <PaneBoundary resetKey={section}>{render ? render(props) : null}</PaneBoundary>
          </div>
        </main>
      </div>
    </div>
  )
}
