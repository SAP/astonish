import { useState } from 'react'
import { AlertTriangle, Cloud, FolderGit2, FolderPlus, Plus, Trash2 } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import type { ConfigSummary, Repository } from './localEngine'

export interface RepositoriesSidebarProps {
  repositories: Repository[]
  loading: boolean
  selectedId: string | null
  notice: string | null
  error: string | null
  config: ConfigSummary | null
  /** Set when the shared configuration exists but could not be read. */
  configError?: string | null
  onSelect: (id: string) => void
  onAdd: () => void
  onRemove: (id: string) => void
}

export default function RepositoriesSidebar({
  repositories, loading, selectedId, notice, error, config, configError, onSelect, onAdd, onRemove,
}: RepositoriesSidebarProps) {
  const [confirmId, setConfirmId] = useState<string | null>(null)

  return (
    <aside className="flex h-full w-[280px] shrink-0 flex-col border-r border-border bg-card/40">
      <div className="flex items-center justify-between px-4 pb-2 pt-4">
        <h2 className="text-xs font-semibold uppercase tracking-wide text-muted-foreground">Repositories</h2>
        <Button variant="ghost" size="icon-sm" aria-label="Add folder" onClick={onAdd}>
          <Plus />
        </Button>
      </div>
      {notice && <p role="status" className="px-4 pb-2 text-xs text-muted-foreground">{notice}</p>}
      {error && <p role="alert" className="px-4 pb-2 text-xs text-destructive">{error}</p>}

      <nav className="min-h-0 flex-1 overflow-y-auto px-2" aria-label="Repositories">
        {loading && repositories.length === 0 && (
          <div className="space-y-2 px-2 py-1" aria-label="Loading repositories">
            <div className="h-8 animate-pulse rounded-md bg-muted" />
            <div className="h-8 animate-pulse rounded-md bg-muted" />
          </div>
        )}
        {!loading && repositories.length === 0 && (
          <button
            type="button"
            onClick={onAdd}
            className="flex w-full items-center gap-2 rounded-md px-2 py-2 text-left text-sm text-muted-foreground hover:bg-[color:var(--item-hover)]"
          >
            <FolderPlus className="size-4" /> Add folder
          </button>
        )}
        <ul className="space-y-0.5">
          {repositories.map(repo => (
            <li key={repo.id}>
              {confirmId === repo.id ? (
                <div className="rounded-md bg-[color:var(--item-hover)] px-2 py-2 text-xs">
                  <p className="text-foreground">Remove from list? Files are not deleted.</p>
                  <div className="mt-2 flex gap-2">
                    <Button size="sm" variant="destructive" onClick={() => { setConfirmId(null); onRemove(repo.id) }}>Yes</Button>
                    <Button size="sm" variant="outline" onClick={() => setConfirmId(null)}>No</Button>
                  </div>
                </div>
              ) : (
                <div
                  className={cn(
                    'group flex items-center gap-2 rounded-md px-2 py-1.5 text-sm',
                    selectedId === repo.id ? 'bg-[color:var(--item-active)]' : 'hover:bg-[color:var(--item-hover)]',
                    repo.missing && 'opacity-60',
                  )}
                >
                  <button
                    type="button"
                    title={repo.path}
                    aria-current={selectedId === repo.id ? 'true' : undefined}
                    onClick={() => onSelect(repo.id)}
                    className="flex min-w-0 flex-1 items-center gap-2 text-left"
                  >
                    <FolderGit2 className="size-4 shrink-0 text-muted-foreground" />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-foreground">{repo.name}</span>
                      <span className="block truncate text-xs text-muted-foreground">
                        {repo.missing ? 'Folder not found' : repo.isGit ? (repo.branch || 'detached HEAD') : 'not a git repository'}
                      </span>
                    </span>
                    {repo.missing && (
                      <span className="rounded border border-border px-1.5 text-[10px] uppercase text-muted-foreground">Missing</span>
                    )}
                  </button>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label={`Remove ${repo.name}`}
                    className="opacity-0 focus:opacity-100 group-hover:opacity-100"
                    onClick={() => setConfirmId(repo.id)}
                  >
                    <Trash2 />
                  </Button>
                </div>
              )}
            </li>
          ))}
        </ul>
      </nav>

      <div className="space-y-2 border-t border-border px-4 py-3 text-xs">
        {configError ? (
          <p className="flex items-center gap-1.5 text-destructive" role="note" title={configError}>
            <AlertTriangle className="size-3.5 shrink-0" />
            <span>The Astonish configuration could not be read</span>
          </p>
        ) : !config ? (
          <p className="text-muted-foreground">Reading configuration…</p>
        ) : config.configured ? (
          <p className="truncate text-muted-foreground" title={config.configFile}>
            Model: <span className="text-foreground">{config.defaultProvider} · {config.defaultModel || 'default'}</span>
          </p>
        ) : (
          <p className="flex items-center gap-1.5 text-muted-foreground" role="note">
            <AlertTriangle className="size-3.5 shrink-0" />
            <span>No model configured — run <code>astonish setup</code></span>
          </p>
        )}
        <Button variant="outline" size="sm" className="w-full" disabled title="Available in a later version">
          <Cloud /> Connect to a platform…
        </Button>
      </div>
    </aside>
  )
}
