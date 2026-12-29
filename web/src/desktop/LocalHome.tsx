import { useState } from 'react'
import { AlertCircle, FolderGit2, Loader2, Monitor } from 'lucide-react'

import CodeComposer from '@/code/CodeComposer'
import { loadCodeMode, saveCodeMode, type CodeModeId } from '@/code/codeModes'
import type { Repository } from './localEngine'
import { LOCAL_AUTO_APPROVE_HINT } from './LocalSessionView'

export const MISSING_FOLDER_TEXT = 'This folder no longer exists.'

export interface LocalStartRequest {
  text: string
  mode: CodeModeId
  autoApprove: boolean
}

export interface LocalHomeProps {
  repository: Repository
  /** Creates a session and hands it the first turn. */
  onStart: (request: LocalStartRequest) => void
  /** True while the session is being created. */
  starting?: boolean
  error?: string | null
}

/** A repository's start page, like the Code Cloud home: describe the change to start a session. */
export default function LocalHome({ repository, onStart, starting, error }: LocalHomeProps) {
  const [text, setText] = useState('')
  const [mode, setModeState] = useState<CodeModeId>(() => loadCodeMode())
  const [autoApprove, setAutoApprove] = useState(false)
  const setMode = (m: CodeModeId) => { setModeState(m); saveCodeMode(m) }

  const start = () => {
    const value = text.trim()
    if (!value || starting) return
    onStart({ text: value, mode, autoApprove })
    setText('')
  }

  return (
    <div className="h-full min-h-0 overflow-y-auto">
      <div className="mx-auto flex min-h-full w-full max-w-3xl flex-col items-center justify-center gap-8 px-6 py-12">
        <div className="flex flex-col items-center gap-4 text-center">
          <div className="flex size-14 items-center justify-center rounded-2xl bg-secondary text-foreground ring-1 ring-[color:var(--border)]">
            <FolderGit2 className="size-7" aria-hidden />
          </div>
          <div className="space-y-2">
            <h1 className="text-3xl font-semibold tracking-tight text-foreground">{repository.name}</h1>
            <p className="mx-auto max-w-md break-all font-mono text-xs text-muted-foreground">{repository.path}</p>
          </div>
        </div>
        {repository.missing ? (
          <p className="text-sm text-destructive">{MISSING_FOLDER_TEXT}</p>
        ) : (
          <>
            <div className="w-full">
              <div className="mb-2 flex flex-wrap items-center gap-2 px-1" aria-label="Session context">
                <span className="inline-flex items-center gap-1.5 rounded-full border border-[color:var(--border-soft)] bg-background/60 px-2.5 py-1 text-[11px] font-medium text-foreground">
                  <Monitor className="size-3 text-muted-foreground" aria-hidden /> This Mac
                </span>
                <span className="inline-flex items-center gap-1.5 rounded-full border border-[color:var(--border-soft)] bg-background/60 px-2.5 py-1 text-[11px] font-medium text-foreground">
                  <FolderGit2 className="size-3 text-muted-foreground" aria-hidden /> {repository.isGit ? (repository.branch || 'detached HEAD') : 'not a git repository'}
                </span>
              </div>
              <CodeComposer
                variant="docked"
                value={text}
                onChange={setText}
                onSubmit={start}
                mode={mode}
                onModeChange={setMode}
                autoApprove={autoApprove}
                onAutoApproveChange={setAutoApprove}
                allowFactory={false}
                autoApproveHint={LOCAL_AUTO_APPROVE_HINT}
                busy={starting}
                autoFocus
                placeholder={`Describe what you want to change in ${repository.name}…`}
              />
            </div>
            {starting && (
              <div role="status" className="flex items-center gap-2 text-sm text-muted-foreground">
                <Loader2 className="size-4 animate-spin text-primary" aria-hidden /> Starting session…
              </div>
            )}
            {error && !starting && (
              <div role="alert" className="flex w-full items-start gap-3 rounded-xl border border-destructive/30 bg-destructive/10 px-4 py-3 text-sm">
                <AlertCircle className="mt-0.5 size-4 shrink-0 text-destructive" aria-hidden />
                <div className="min-w-0 flex-1">
                  <p className="font-medium text-foreground">Couldn't start a session</p>
                  <p className="mt-0.5 break-words text-muted-foreground">{error}</p>
                </div>
              </div>
            )}
          </>
        )}
      </div>
    </div>
  )
}
