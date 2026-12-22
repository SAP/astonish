import { useState, useMemo, type ReactNode } from 'react'
import { Plus, Trash2, Store, Search, ChevronDown, ChevronRight, FolderOpen, Upload, GitFork, User, Users } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { cn } from '@/lib/utils'
import { snakeToTitleCase } from '../utils/formatters'
import { sidebarHeadingClass, sidebarRowClass, sidebarRowPaddingClass, sidebarTitleClass } from './chat/sidebarPresentation'

interface Agent {
  id: string
  name: string
  description?: string
  source: string
  scope?: string // "personal" | "team" (platform mode only)
  tapName?: string
}

interface SidebarProps {
  agents: Agent[]
  selectedAgent: Agent | null
  onAgentSelect: (agent: Agent) => void
  onCreateNew: () => void
  onDeleteAgent: (agent: Agent) => void
  onPublishFlow?: (agent: Agent) => void
  onForkFlow?: (agent: Agent) => void
  isLoading: boolean
}

interface GroupedAgents {
  personal: Agent[]
  team: Agent[]
  local: Agent[]
  official: Agent[]
  taps: Record<string, Agent[]>
}

export default function Sidebar({
  agents,
  selectedAgent,
  onAgentSelect,
  onCreateNew,
  onDeleteAgent,
  onPublishFlow,
  onForkFlow,
  isLoading,
}: SidebarProps) {
  const [searchQuery, setSearchQuery] = useState('')
  const [sourceFilter, setSourceFilter] = useState('all') // 'all', 'local', 'official', or tap name
  const [collapsedSections, setCollapsedSections] = useState<Record<string, boolean>>({})

  const isPlatformMode = useMemo(() => agents.some(a => a.scope), [agents])

  const sources = useMemo(() => {
    const srcSet = new Set<string>()
    agents.forEach(a => {
      if (a.scope === 'personal') srcSet.add('personal')
      else if (a.scope === 'team') srcSet.add('team')
      else if (a.source === 'store') srcSet.add(a.tapName || 'official')
      else srcSet.add('local')
    })
    return Array.from(srcSet)
  }, [agents])

  const groupedAgents = useMemo((): GroupedAgents => {
    let filtered = agents.filter(a =>
      a.name.toLowerCase().includes(searchQuery.toLowerCase()) ||
      (a.description && a.description.toLowerCase().includes(searchQuery.toLowerCase()))
    )

    if (sourceFilter !== 'all') {
      filtered = filtered.filter(a => {
        if (sourceFilter === 'personal') return a.scope === 'personal'
        if (sourceFilter === 'team') return a.scope === 'team'
        if (sourceFilter === 'local') return !a.scope && a.source !== 'store'
        if (sourceFilter === 'official') return a.source === 'store' && a.tapName === 'official'
        return a.source === 'store' && a.tapName === sourceFilter
      })
    }

    const groups: GroupedAgents = {
      personal: [],
      team: [],
      local: [],
      official: [],
      taps: {},
    }

    filtered.forEach(a => {
      if (a.scope === 'personal') {
        groups.personal.push(a)
      } else if (a.scope === 'team') {
        groups.team.push(a)
      } else if (a.source !== 'store') {
        groups.local.push(a)
      } else if (a.tapName === 'official') {
        groups.official.push(a)
      } else {
        const tap = a.tapName || 'unknown'
        if (!groups.taps[tap]) groups.taps[tap] = []
        groups.taps[tap].push(a)
      }
    })

    return groups
  }, [agents, searchQuery, sourceFilter])

  const toggleSection = (section: string) => {
    setCollapsedSections(prev => ({
      ...prev,
      [section]: !prev[section],
    }))
  }

  const renderAgentList = (agentList: Agent[]): ReactNode => (
    <div className="flex flex-col gap-px">
      {agentList.map((agent) => {
        const isSelected = selectedAgent?.id === agent.id
        return (
          <div
            key={agent.id}
            className={cn(
              sidebarRowClass, 'gap-0.5 pr-1', agent.description && 'h-auto min-h-[var(--app-row-height)] py-1',
              isSelected
                ? 'bg-[color:var(--item-active)]'
                : 'hover:bg-[color:var(--item-hover)]'
            )}
          >
            <button
              onClick={() => onAgentSelect(agent)}
              className={cn('flex h-full min-w-0 flex-1 items-center text-left', sidebarRowPaddingClass, 'pr-1')}
              title={agent.description || ''}
            >
              <span className="flex min-w-0 flex-1 flex-col">
                <span className={sidebarTitleClass}>
                  {snakeToTitleCase(agent.name.includes('/') ? agent.name.split('/').pop()! : agent.name)}
                </span>
                {agent.description && (
                  <span className="truncate text-[12px] leading-4 text-[color:var(--text-faint)]">{agent.description}</span>
                )}
              </span>
            </button>

            {agent.scope === 'personal' && onPublishFlow && (
              <Button
                type="button"
                variant="ghost"
                size="icon"
                onClick={(e: React.MouseEvent) => {
                  e.stopPropagation()
                  onPublishFlow(agent)
                }}
                className="size-7 shrink-0 rounded-md text-muted-foreground sidebar-row-action transition-colors hover:bg-[color:var(--item-active)] hover:text-foreground"
                title="Publish to Team"
              >
                <Upload size={14} />
              </Button>
            )}
            {agent.scope === 'team' && onForkFlow && (
              <Button
                type="button"
                variant="ghost"
                size="icon"
                onClick={(e: React.MouseEvent) => {
                  e.stopPropagation()
                  onForkFlow(agent)
                }}
                className="size-7 shrink-0 rounded-md text-muted-foreground sidebar-row-action transition-colors hover:bg-[color:var(--item-active)] hover:text-foreground"
                title="Fork to Personal"
              >
                <GitFork size={14} />
              </Button>
            )}
            <Button
              type="button"
              variant="ghost"
              size="icon"
              onClick={(e: React.MouseEvent) => {
                e.stopPropagation()
                onDeleteAgent(agent)
              }}
              className="size-7 shrink-0 rounded-md text-muted-foreground sidebar-row-action transition-colors hover:bg-destructive/10 hover:text-destructive"
              title={agent.source === 'store' ? 'Uninstall flow' : 'Delete agent'}
            >
              <Trash2 size={14} />
            </Button>
          </div>
        )
      })}
    </div>
  )

  const renderSection = (title: string, agents: Agent[], icon: ReactNode, sectionKey: string): ReactNode => {
    if (agents.length === 0) return null
    const isCollapsed = collapsedSections[sectionKey]

    return (
      <div className="mb-2">
        <button
          onClick={() => toggleSection(sectionKey)}
          className={cn(sidebarHeadingClass, 'flex h-8 w-full items-center gap-1.5 rounded-lg transition-colors hover:bg-[color:var(--item-hover)] hover:text-foreground')}
        >
          {isCollapsed ? <ChevronRight size={12} /> : <ChevronDown size={12} />}
          <span className="text-muted-foreground">{icon}</span>
          <span>{title}</span>
          <span className="ml-auto text-[12px] tabular-nums text-[color:var(--text-faint)]">{agents.length}</span>
        </button>
        {!isCollapsed && renderAgentList(agents)}
      </div>
    )
  }

  return (
    <div className="flex w-[var(--app-sidebar-width)] min-w-[var(--app-sidebar-width)] shrink-0 flex-col border-r border-border bg-[color:var(--sidebar-background)]">
      <div className="px-2 pt-2 pb-1">
        <Button onClick={onCreateNew} variant="ghost" className="h-9 w-full justify-start gap-2 rounded-[10px] px-2.5 text-[14px] font-medium text-foreground shadow-none hover:bg-[color:var(--item-hover)]">
          <Plus size={16} />
          New Flow
        </Button>
      </div>

      <div className="space-y-2 px-2 pb-2">
        <div className="relative">
          <Search size={14} className="absolute left-2.5 top-1/2 -translate-y-1/2 text-[color:var(--text-faint,var(--text-muted))]" />
          <Input
            type="text"
            placeholder="Search flows"
            value={searchQuery}
            onChange={(e: React.ChangeEvent<HTMLInputElement>) => setSearchQuery(e.target.value)}
            className="h-9 rounded-full border-0 bg-[color:var(--search-bg)] pl-8 text-[13.5px] shadow-none"
          />
        </div>

        <Select value={sourceFilter} onValueChange={setSourceFilter}>
          <SelectTrigger className="h-8 w-full rounded-full border-0 bg-secondary px-3 text-[12.5px] text-foreground shadow-none">
            <SelectValue placeholder="All Sources" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">All Sources</SelectItem>
            {isPlatformMode && <SelectItem value="personal">Personal</SelectItem>}
            {isPlatformMode && <SelectItem value="team">Team</SelectItem>}
            {!isPlatformMode && <SelectItem value="local">Local</SelectItem>}
            <SelectItem value="official">Official Store</SelectItem>
            {sources.filter(s => !['local', 'official', 'personal', 'team'].includes(s)).map(tap => (
              <SelectItem key={tap} value={tap}>{tap}</SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>

      <div className="flex-1 space-y-2 overflow-y-auto px-2 pb-3">
        {isLoading ? (
          <div className="space-y-2 py-4">
            <Skeleton className="h-8 w-full" />
            <Skeleton className="h-8 w-11/12" />
            <Skeleton className="h-8 w-10/12" />
          </div>
        ) : (
          <>
            {isPlatformMode && renderSection('Personal', groupedAgents.personal, <User size={12} />, 'personal')}
            {isPlatformMode && renderSection('Team', groupedAgents.team, <Users size={12} />, 'team')}
            {!isPlatformMode && renderSection('Local', groupedAgents.local, <FolderOpen size={12} />, 'local')}
            {renderSection('Official Store', groupedAgents.official, <Store size={12} />, 'official')}

            {Object.entries(groupedAgents.taps).map(([tapName, tapAgents]) => (
              <div key={`tap-${tapName}`}>
                {renderSection(tapName, tapAgents, <Store size={12} />, `tap-${tapName}`)}
              </div>
            ))}

            {groupedAgents.personal.length === 0 &&
             groupedAgents.team.length === 0 &&
             groupedAgents.local.length === 0 &&
             groupedAgents.official.length === 0 &&
             Object.keys(groupedAgents.taps).length === 0 && (
              <div className="rounded-lg border border-dashed border-border px-3 py-8 text-center text-sm text-muted-foreground">
                {searchQuery ? 'No flows match your search' : 'No flows available'}
              </div>
            )}
          </>
        )}
      </div>
    </div>
  )
}
