import { FolderPlus, GitBranch, Link2 } from 'lucide-react'

import { Button } from '@/components/ui/button'
import type { Repository } from './localEngine'

export interface DesktopHomeProps {
  repositories: Repository[]
  loading: boolean
  selected: Repository | null
  onAdd: () => void
}

export default function DesktopHome({ repositories, loading, selected, onAdd }: DesktopHomeProps) {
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

  return (
    <div className="mx-auto flex h-full max-w-2xl flex-col justify-center gap-3 px-8">
      <h1 className="text-xl font-semibold text-foreground">{selected.name}</h1>
      <p className="break-all font-mono text-xs text-muted-foreground">{selected.path}</p>
      {selected.missing ? (
        <p className="text-sm text-destructive">This folder no longer exists. Remove it from the list or restore it.</p>
      ) : (
        <div className="space-y-1 text-sm text-muted-foreground">
          <p className="flex items-center gap-2"><GitBranch className="size-4" />{selected.isGit ? (selected.branch || 'detached HEAD') : 'not a git repository'}</p>
          {selected.remote && <p className="flex items-center gap-2 break-all"><Link2 className="size-4 shrink-0" />{selected.remote}</p>}
        </div>
      )}
      <p className="pt-4 text-xs text-muted-foreground">Sessions arrive in the next phase.</p>
    </div>
  )
}
