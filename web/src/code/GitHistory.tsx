import { useCallback, useEffect, useState } from 'react'
import { ChevronLeft, GitCommitHorizontal, Loader2 } from 'lucide-react'

import type { CodeGitCommit } from '@/api/code'
import { formatTimeAgo } from '@/components/fleet/fleetUtils'
import GitDiffView from './GitDiffView'
import { codeGitSource, type GitDataSource } from './gitSource'

export interface GitHistoryProps {
  sessionId: string
  refreshSignal: number
  /** Where history comes from (defaults to the Code Cloud API). */
  source?: GitDataSource
}

/** Commit history of the session checkout; click a commit to see its diff. */
export default function GitHistory({ sessionId, refreshSignal, source = codeGitSource }: GitHistoryProps) {
  const [commits, setCommits] = useState<CodeGitCommit[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [open, setOpen] = useState<CodeGitCommit | null>(null)
  const [show, setShow] = useState<string | null>(null)

  const load = useCallback(async () => {
    try {
      setCommits(await source.log(sessionId))
      setError(null)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }, [sessionId, source])

  useEffect(() => { void load() }, [load, refreshSignal])

  const openCommit = async (c: CodeGitCommit) => {
    setOpen(c)
    setShow(null)
    try {
      setShow(await source.show(sessionId, c.sha))
    } catch (err) {
      setShow(err instanceof Error ? err.message : String(err))
    }
  }

  if (open) {
    return (
      <div className="flex h-full min-h-0 flex-col">
        <div className="flex items-center gap-2 border-b border-border px-3 py-2">
          <button type="button" onClick={() => setOpen(null)} aria-label="Back to history"
            className="rounded-md p-1 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground">
            <ChevronLeft className="size-3.5" aria-hidden />
          </button>
          <span className="font-mono text-[11px] text-primary">{open.short}</span>
          <span className="min-w-0 flex-1 truncate text-xs text-foreground">{open.subject}</span>
        </div>
        <div className="min-h-0 flex-1 overflow-auto">
          {show === null ? <div className="flex justify-center py-10"><Loader2 className="size-4 animate-spin text-primary" aria-hidden /></div> : <GitDiffView diff={show} />}
        </div>
      </div>
    )
  }

  if (error) return <p className="px-3 py-6 text-center text-xs text-muted-foreground">{error}</p>
  if (commits === null) return <div className="flex justify-center py-10"><Loader2 className="size-4 animate-spin text-primary" aria-label="Loading history" /></div>
  if (commits.length === 0) return <p className="px-3 py-6 text-center text-xs text-muted-foreground">No commits yet</p>
  return (
    <ul className="py-1" aria-label="Commit history">
      {commits.map(c => (
        <li key={c.sha}>
          <button type="button" onClick={() => { void openCommit(c) }}
            className="flex w-full items-start gap-2 px-3 py-1.5 text-left transition hover:bg-[color:var(--item-hover)]">
            <GitCommitHorizontal className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
            <span className="min-w-0 flex-1">
              <span className="block truncate text-xs text-foreground">{c.subject}</span>
              <span className="block truncate text-[10px] text-muted-foreground">
                <span className="font-mono">{c.short}</span> · {c.author} · {formatTimeAgo(c.date)}
                {c.refs && <span className="ml-1 font-mono text-primary">{c.refs.replace(/HEAD -> /, '')}</span>}
              </span>
            </span>
          </button>
        </li>
      ))}
    </ul>
  )
}
